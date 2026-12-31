// Package parameters validates and renders the inputs to a single AgentRun.
package parameters

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/valyala/fasttemplate"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

// Preserve scalar types until the container boundary. In particular, a quoted
// number is a string, and integer parameters never pass through a float.
func parameterValue(p api.Parameter, raw apiextensionsv1.JSON) (string, error) {
	var value string
	valid := false
	switch p.Type {
	case "string":
		valid = len(raw.Raw) > 0 && raw.Raw[0] == '"' && json.Unmarshal(raw.Raw, &value) == nil
	case "integer":
		var n int64
		valid = string(raw.Raw) != "null" && json.Unmarshal(raw.Raw, &n) == nil
		value = strconv.FormatInt(n, 10)
	case "boolean":
		value = string(raw.Raw)
		valid = value == "true" || value == "false"
	}
	if !valid || strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("parameter %q must be a valid %s", p.Name, p.Type)
	}
	return value, nil
}

// Only literal environment values and individual arguments are templates.
// Secret selectors, images, paths and identities never enter the renderer.
func renderRuntime(runtime *api.AgentRuntime, values map[string]string) error {
	used := make(map[string]bool)
	remaining := 256 << 10
	render := func(template string) (string, error) {
		if !strings.Contains(template, "${") {
			return template, nil
		}
		parsed, err := fasttemplate.NewTemplate(template, "${", "}")
		if err != nil {
			return "", fmt.Errorf("unterminated parameter placeholder")
		}
		var out strings.Builder
		_, err = parsed.ExecuteFunc(&out, func(w io.Writer, name string) (int, error) {
			value, ok := values[name]
			if !ok {
				return 0, fmt.Errorf("undeclared parameter %q", name)
			}
			if out.Len()+len(value) > 65536 {
				return 0, fmt.Errorf("rendered value exceeds 64 KiB")
			}
			used[name] = true
			return io.WriteString(w, value)
		})
		if err != nil {
			return "", err
		}
		// Escape dollars in the entire rendered string, including boundaries
		// between tokens. Kubelet otherwise expands $(SECRET) a second time.
		result := strings.ReplaceAll(out.String(), "$", "$$")
		if len(result) > 65536 {
			return "", fmt.Errorf("rendered value exceeds 64 KiB")
		}
		remaining -= len(result)
		if remaining < 0 {
			return "", fmt.Errorf("rendered template exceeds 256 KiB")
		}
		return result, nil
	}
	for i := range runtime.Env {
		env := &runtime.Env[i]
		if env.ValueFrom != nil {
			continue
		}
		rendered, err := render(env.Value)
		if err != nil {
			return fmt.Errorf("env %s: %w", env.Name, err)
		}
		env.Value = rendered
	}
	for i, arg := range runtime.Args {
		rendered, err := render(arg)
		if err != nil {
			return fmt.Errorf("argument %d: %w", i, err)
		}
		runtime.Args[i] = rendered
	}
	for name := range values {
		if !used[name] {
			return fmt.Errorf("unused parameter %q", name)
		}
	}
	return nil
}

// Validate checks the declared parameters, defaults and runtime template.
func Validate(spec *api.AgentSpec) error {
	defaults := make(map[string]string, len(spec.Parameters))
	for _, p := range spec.Parameters {
		if p.Required && p.Default != nil {
			return fmt.Errorf("required parameter %q cannot have a default", p.Name)
		}
		defaults[p.Name] = ""
		if p.Default != nil {
			value, err := parameterValue(p, *p.Default)
			if err != nil {
				return fmt.Errorf("invalid default: %w", err)
			}
			defaults[p.Name] = value
		}
	}
	return renderRuntime(spec.Runtime.DeepCopy(), defaults)
}

// Render validates caller values and returns a copy of the runtime for one run.
func Render(spec *api.AgentSpec, supplied map[string]apiextensionsv1.JSON) (*api.AgentRuntime, error) {
	values := make(map[string]string, len(spec.Parameters))
	for _, p := range spec.Parameters {
		raw, ok := supplied[p.Name]
		if !ok {
			if p.Required {
				return nil, fmt.Errorf("missing required parameter %q", p.Name)
			}
			if p.Default == nil {
				values[p.Name] = ""
				continue
			}
			raw = *p.Default
		}
		value, err := parameterValue(p, raw)
		if err != nil {
			return nil, err
		}
		values[p.Name] = value
	}
	for name := range supplied {
		if _, ok := values[name]; !ok {
			return nil, fmt.Errorf("unknown parameter %q", name)
		}
	}
	runtime := spec.Runtime.DeepCopy()
	if err := renderRuntime(runtime, values); err != nil {
		return nil, err
	}
	return runtime, nil
}
