package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
)

const maxRequestBytes = 1 << 20

type identityKey struct{}

func identity(ctx context.Context) authenticationv1.UserInfo {
	user, _ := ctx.Value(identityKey{}).(authenticationv1.UserInfo)
	return user
}

// Handler serves authenticated machine clients. Browser origins are not supported.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", g.mcpHandler())
	mux.HandleFunc("GET /v1/agents", g.listHTTP)
	mux.HandleFunc("GET /v1/agents/{name}", g.describeHTTP)
	mux.HandleFunc("POST /v1/agents/{name}/invoke", g.invokeHTTP)
	return g.protect(mux)
}

func (g *Gateway) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if len(r.Header.Values("Origin")) > 0 {
			respond(w, 0, nil, errOrigin)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(r.Header.Values("Authorization")) != 1 {
			respond(w, 0, nil, ErrUnauthenticated)
			return
		}
		user, err := g.auth.Authenticate(ctx, token)
		if err != nil {
			respond(w, 0, nil, err)
			return
		}
		r.Header.Del("Authorization")
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, identityKey{}, user)))
	})
}

func (g *Gateway) listHTTP(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		respond(w, 0, nil, errInvalid)
		return
	}
	for key, v := range values {
		if (key != "skill" && key != "tag") || len(v) != 1 || v[0] == "" {
			respond(w, 0, nil, errInvalid)
			return
		}
	}
	out, err := g.search(r.Context(), identity(r.Context()), query{Skill: values.Get("skill"), Tag: values.Get("tag")})
	respond(w, http.StatusOK, out, err)
}

func (g *Gateway) describeHTTP(w http.ResponseWriter, r *http.Request) {
	out, err := g.describe(r.Context(), identity(r.Context()), r.PathValue("name"))
	respond(w, http.StatusOK, out, err)
}

func (g *Gateway) invokeHTTP(w http.ResponseWriter, r *http.Request) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		respond(w, 0, nil, errMedia)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			respond(w, 0, nil, errLimit)
			return
		}
		respond(w, 0, nil, errInvalid)
		return
	}
	var in invocation
	if decodeObject(data, &in) != nil {
		respond(w, 0, nil, errInvalid)
		return
	}
	out, err := g.invoke(r.Context(), identity(r.Context()), r.PathValue("name"), in)
	respond(w, http.StatusAccepted, out, err)
}

var (
	errOrigin = errors.New("browser origins are not supported")
	errMedia  = errors.New("expected application/json")
	errLimit  = errors.New("request too large")
)

// Keep upstream API details, token diagnostics and runtime settings out of responses.
func publicFailure(err error) (int, string) {
	switch err {
	case ErrUnauthenticated:
		return http.StatusUnauthorized, err.Error()
	case errForbidden, errOrigin:
		return http.StatusForbidden, err.Error()
	case errInvalid:
		return http.StatusBadRequest, err.Error()
	case errMissing:
		return http.StatusNotFound, err.Error()
	case errUnsupported:
		return http.StatusNotImplemented, err.Error()
	case errParameters:
		return http.StatusUnprocessableEntity, err.Error()
	case errMedia:
		return http.StatusUnsupportedMediaType, err.Error()
	case errLimit:
		return http.StatusRequestEntityTooLarge, err.Error()
	case errNotReady, errSubmission:
		return http.StatusServiceUnavailable, err.Error()
	default:
		return http.StatusServiceUnavailable, errUnavailable.Error()
	}
}

func respond(w http.ResponseWriter, status int, out any, err error) {
	if err != nil {
		code, message := publicFailure(err)
		status = code
		out = map[string]string{"error": message}
		if code == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}
