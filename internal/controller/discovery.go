package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	corev1 "k8s.io/api/core/v1"

	api "github.com/petersapountzis/kohort/api/v1alpha1"
)

const maxCardBytes = 256 << 10

// Only connect to the verified ClusterIP. Do not use environment proxies,
// redirects or any address advertised by the workload.
var discoveryClient = &http.Client{
	Timeout:       5 * time.Second,
	Transport:     &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func fetchAgentCard(ctx context.Context, service *corev1.Service) (*api.CardDefinition, error) {
	ip := net.ParseIP(service.Spec.ClusterIP)
	if ip == nil || !ip.IsGlobalUnicast() {
		return nil, errors.New("invalid Service address")
	}
	endpoint := "http://" + net.JoinHostPort(ip.String(), "80") + "/.well-known/agent-card.json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Host = service.Name + "." + service.Namespace + ".svc.cluster.local"
	resp, err := discoveryClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read runtime card: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("runtime card returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCardBytes+1))
	if err != nil || len(data) > maxCardBytes {
		return nil, errors.New("unreadable or oversized runtime card")
	}
	return decodeAgentCard(data, service)
}

// Map only supported public fields. The Agent, never a remote response,
// supplies the invocation parameters and target identity.
func decodeAgentCard(data []byte, service *corev1.Service) (*api.CardDefinition, error) {
	var card a2a.AgentCard
	if json.Unmarshal(data, &card) != nil || card.Name == "" || card.Description == "" || card.Version == "" ||
		len(card.Skills) == 0 || len(card.SupportedInterfaces) == 0 || len(card.DefaultInputModes) == 0 || len(card.DefaultOutputModes) == 0 {
		return nil, errors.New("invalid A2A Agent Card")
	}
	out := &api.CardDefinition{
		Description: card.Description, Version: card.Version,
		DefaultInputModes: card.DefaultInputModes, DefaultOutputModes: card.DefaultOutputModes,
		Capabilities: &api.AgentCapabilities{Streaming: card.Capabilities.Streaming, PushNotifications: card.Capabilities.PushNotifications},
	}
	for _, skill := range card.Skills {
		if skill.ID == "" || skill.Name == "" {
			return nil, errors.New("missing A2A skill ID or name")
		}
		out.Skills = append(out.Skills, api.AgentSkill{ID: skill.ID, Name: skill.Name, Description: skill.Description, Tags: skill.Tags})
	}
	for _, endpoint := range card.SupportedInterfaces {
		if endpoint == nil || endpoint.ProtocolVersion != a2a.Version {
			continue
		}
		switch endpoint.ProtocolBinding {
		case a2a.TransportProtocolJSONRPC, a2a.TransportProtocolHTTPJSON, a2a.TransportProtocolGRPC:
		default:
			continue
		}
		u, err := url.Parse(endpoint.URL)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.Scheme+"://"+u.Host != serviceURL(service) {
			continue
		}
		if u.Path == "" {
			u.Path = "/"
		}
		out.SupportedInterfaces = append(out.SupportedInterfaces, api.AgentInterfaceSpec{
			ProtocolBinding: endpoint.ProtocolBinding, ProtocolVersion: endpoint.ProtocolVersion, Path: u.Path,
		})
	}
	if len(out.SupportedInterfaces) == 0 {
		return nil, errors.New("no A2A 1.0 interface on the managed Service")
	}
	return out, nil
}
