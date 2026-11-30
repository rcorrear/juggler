//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

// Package jev is the provider for TypeSafe's Jev, a decision model. Jev does not
// chat: it is given some text and questions about it and answers with
// probabilities and picks, never with generated text. So the provider is a
// provider.Decider and deliberately not a provider.ConversationProvider, and it
// is marked DecisionOnly so no chat picker offers its models.
package jev

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"juggler/cmd/juggler/msg"
	"juggler/cmd/juggler/providers/provider"
	"juggler/cmd/juggler/providers/systemone"
	"juggler/cmd/juggler/providers/utils"
	"juggler/internal/httpx"
)

const (
	// Name is the registry name of the provider.
	Name = "jev"

	defaultBaseURL = "https://api.typesafe.ai/v1"
)

// Register adds the Jev provider to the global registry. Called explicitly from
// the built-in list; no init()-time side effects.
func Register() {
	provider.RegisterProvider(provider.ProviderInfo{
		Name:          Name,
		DisplayName:   "Jev (TypeSafe)",
		Description:   msg.New("Jev, TypeSafe's decision model. It answers yes/no, choice and score questions with probabilities instead of writing text, so it is cheap and fast enough to judge things like tool approvals. It cannot be used for chat."),
		ConfigKeyName: "jev_api_key",
		// TypeSafe's own name for the variable, so a key already exported for its
		// SDKs is found without being typed in again.
		EnvVarName:               "TYPESAFE_API_KEY",
		APIKeyURL:                "https://console.typesafe.ai/keys",
		ModelContextWindows:      ModelContextWindows,
		ResolveModelCapabilities: resolveCapabilities,
		Decisions:                true,
		DecisionOnly:             true,
	}, func(cfg provider.Config) (provider.Provider, error) {
		return New(cfg), nil
	})
}

// Client talks to the Jev API.
type Client struct {
	apiKey  string
	model   string
	baseURL string
	headers map[string]string
	http    *http.Client
}

var (
	_ provider.Provider = (*Client)(nil)
	_ provider.Decider  = (*Client)(nil)
)

// New builds a Client from cfg. cfg.BaseURL, when set, replaces the endpoint.
func New(cfg provider.Config) *Client {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = defaultBaseURL
	}
	return &Client{
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		baseURL: base,
		headers: cfg.Headers,
		// No client-level timeout: the caller's context carries the deadline, and
		// a fixed one here would cut off a bound the caller chose to allow.
		http: httpx.Client(0),
	}
}

// Name returns the provider's registry name.
func (c *Client) Name() string { return Name }

// ListModelsWithInfo lists the models the key can use. The endpoint reports no
// limits, so each window comes from the catalogue, and a model it does not name
// is marked WindowAssumed.
func (c *Client) ListModelsWithInfo(ctx context.Context) ([]provider.ModelInfo, error) {
	var body struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := utils.GetJSON(ctx, c.baseURL+"/models", utils.JSONGetOptions{
		Bearer:  c.apiKey,
		Headers: c.headers,
		Label:   "Jev /models",
		Client:  httpx.Client(30 * time.Second),
	}, &body); err != nil {
		return nil, fmt.Errorf("failed to list models from Jev: %w", err)
	}

	models := make([]provider.ModelInfo, 0, len(body.Models))
	for _, m := range body.Models {
		if m.Name == "" {
			continue
		}
		window, catalogued := contextWindow(m.Name)
		models = append(models, provider.ModelInfo{
			ID:            m.Name,
			ContextWindow: window,
			WindowAssumed: !catalogued,
		})
	}
	return models, nil
}

// Decide answers every question of req about req.State in one call.
func (c *Client) Decide(ctx context.Context, req provider.DecisionRequest) (provider.DecisionResult, error) {
	return systemone.Decide(ctx, systemone.Endpoint{
		BaseURL:  c.baseURL,
		APIKey:   c.apiKey,
		Headers:  c.headers,
		Provider: Name,
		Label:    "Jev",
		HTTP:     c.http,
	}, c.model, req)
}
