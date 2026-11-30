//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

// Package systemone is the client for the System One decision API: TypeSafe's
// own endpoint and OpenRouter's compatible one take the same request and answer
// in the same shape, so every decision provider shares this one wire
// implementation and differs only in where it points and what it is called.
//
// A decision model is given some state and typed questions about it and answers
// with probabilities or picks, never generated text, so the result is a
// provider.DecisionResult.
package systemone

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"juggler/cmd/juggler/providers/provider"
	"juggler/cmd/juggler/providers/utils"
	"juggler/internal/httpx"
)

const (
	// maxResponseBytes bounds what is read of any reply. A decision answers with
	// a few numbers per question, so this is generous; it only exists so a
	// misbehaving endpoint cannot be read into memory without end.
	maxResponseBytes = 4 << 20

	// maxErrorBytes bounds how much of an error body is quoted back.
	maxErrorBytes = 4096

	// statusOverloaded is the non-standard "overloaded" status.
	statusOverloaded = 529
)

// Endpoint is one System One API a decision can be sent to.
type Endpoint struct {
	// BaseURL is the API root; the request goes to BaseURL + "/systemone".
	BaseURL string
	// APIKey is sent as a bearer token.
	APIKey string
	// Headers are extra request headers.
	Headers map[string]string
	// Provider is the registry name, used to label errors.
	Provider string
	// Label is the name a person knows the service by ("Jev", "OpenRouter"),
	// used in the messages and hints shown to them.
	Label string
	// HTTP is the client to use; nil means one with no client-level timeout, so
	// the caller's context carries the deadline and a fixed one here cannot cut
	// off a bound the caller chose to allow.
	HTTP *http.Client
}

// wireQuestion is a question as the API takes it.
type wireQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	// Criteria is a name-to-description object for a choice, an ordered array of
	// level descriptions for a score, and absent for a yes/no.
	Criteria any `json:"criteria,omitempty"`
}

type wireRequest struct {
	Model     string                  `json:"model"`
	State     string                  `json:"state"`
	Questions map[string]wireQuestion `json:"questions"`
}

type wireAnswer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Choice        string             `json:"choice"`
	Score         *float64           `json:"score"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
}

type wireResponse struct {
	// Model is the exact build that answered; only OpenRouter reports it.
	Model   string                `json:"model"`
	Answers map[string]wireAnswer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		// Cost is in USD and only OpenRouter reports it.
		Cost float64 `json:"cost"`
	} `json:"usage"`
}

// toWire translates a provider-neutral question into the API's.
func toWire(q provider.Question) wireQuestion {
	switch q.Kind {
	case provider.QuestionChoice:
		// An option with no description is sent as null, which the API reads as
		// "understood by its name alone".
		criteria := make(map[string]*string, len(q.Options))
		for _, o := range q.Options {
			if o.Description == "" {
				criteria[o.Name] = nil
				continue
			}
			criteria[o.Name] = &o.Description
		}
		return wireQuestion{Type: "choice", Instructions: q.Instructions, Criteria: criteria}
	case provider.QuestionScore:
		levels := make([]string, len(q.Options))
		for i, o := range q.Options {
			levels[i] = o.Description
		}
		return wireQuestion{Type: "score", Instructions: q.Instructions, Criteria: levels}
	default:
		return wireQuestion{Type: "noul", Instructions: q.Instructions}
	}
}

// Decide answers every question of req about req.State in one call to model.
func Decide(ctx context.Context, ep Endpoint, model string, req provider.DecisionRequest) (provider.DecisionResult, error) {
	if err := req.Validate(); err != nil {
		return provider.DecisionResult{}, err
	}
	if model == "" {
		return provider.DecisionResult{}, fmt.Errorf("%s: no model selected", ep.Provider)
	}

	wire := wireRequest{Model: model, State: req.State, Questions: make(map[string]wireQuestion, len(req.Questions))}
	for _, q := range req.Questions {
		wire.Questions[q.ID] = toWire(q)
	}
	payload, err := json.Marshal(wire)
	if err != nil {
		return provider.DecisionResult{}, fmt.Errorf("%s: failed to encode request: %w", ep.Provider, err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(ep.BaseURL, "/")+"/systemone", bytes.NewReader(payload))
	if err != nil {
		return provider.DecisionResult{}, fmt.Errorf("%s: failed to build request: %w", ep.Provider, err)
	}
	for k, v := range ep.Headers {
		httpReq.Header.Set(k, v)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+ep.APIKey)

	client := ep.HTTP
	if client == nil {
		client = httpx.Client(0)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return provider.DecisionResult{}, fmt.Errorf("%s: request failed: %w", ep.Provider, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		return provider.DecisionResult{}, statusError(ep, resp, errorText(strings.TrimSpace(string(raw))))
	}

	var decoded wireResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&decoded); err != nil {
		return provider.DecisionResult{}, fmt.Errorf("%s: failed to decode response: %w", ep.Provider, err)
	}

	result := provider.DecisionResult{
		Answers: make(map[string]provider.Answer, len(req.Questions)),
		Usage:   provider.DecisionUsage{InputTokens: decoded.Usage.InputTokens, OutputTokens: decoded.Usage.OutputTokens, Cost: decoded.Usage.Cost},
		Model:   decoded.Model,
	}
	for _, q := range req.Questions {
		wa, ok := decoded.Answers[q.ID]
		if !ok {
			return provider.DecisionResult{}, fmt.Errorf("%s: no answer for question %q", ep.Provider, q.ID)
		}
		answer, err := fromWire(ep.Provider, q, wa)
		if err != nil {
			return provider.DecisionResult{}, err
		}
		result.Answers[q.ID] = answer
	}
	return result, nil
}

// fromWire checks an answer against the question it belongs to and translates
// it. A reply that does not match its question is an error rather than a guess:
// a verdict built from a misread answer would be worse than none.
func fromWire(name string, q provider.Question, a wireAnswer) (provider.Answer, error) {
	// OpenRouter lets a model decline a question, answering with no value at all.
	if a.Type == "refusal" {
		return provider.Answer{}, &provider.DecisionRefusedError{Provider: name, Question: q.ID}
	}
	switch q.Kind {
	case provider.QuestionYesNo:
		if a.Type != "noul" || a.Noul == nil {
			return provider.Answer{}, fmt.Errorf("%s: answer to %q is not a yes/no probability", name, q.ID)
		}
		if p := *a.Noul; p < 0 || p > 1 {
			return provider.Answer{}, fmt.Errorf("%s: answer to %q has probability %v outside 0 to 1", name, q.ID, p)
		}
		return provider.Answer{Kind: q.Kind, Probability: *a.Noul}, nil

	case provider.QuestionChoice:
		if a.Type != "choice" {
			return provider.Answer{}, fmt.Errorf("%s: answer to %q is not a choice", name, q.ID)
		}
		for _, o := range q.Options {
			if o.Name == a.Choice {
				return provider.Answer{Kind: q.Kind, Choice: a.Choice, Confidence: a.Confidence, Probabilities: a.Probabilities}, nil
			}
		}
		return provider.Answer{}, fmt.Errorf("%s: answer to %q picked %q, which is not one of its options", name, q.ID, a.Choice)

	case provider.QuestionScore:
		if a.Type != "score" || a.Score == nil {
			return provider.Answer{}, fmt.Errorf("%s: answer to %q is not a score", name, q.ID)
		}
		if s := *a.Score; s < 0 || s > float64(len(q.Options)-1) {
			return provider.Answer{}, fmt.Errorf("%s: answer to %q scores %v, outside its %d levels", name, q.ID, s, len(q.Options))
		}
		return provider.Answer{Kind: q.Kind, Score: *a.Score, Confidence: a.Confidence, Probabilities: a.Probabilities}, nil
	}
	return provider.Answer{}, fmt.Errorf("%s: question %q has unknown kind %q", name, q.ID, q.Kind)
}

// errorText reduces an error body to what a person should read. OpenRouter
// wraps its message as {"error":{"message":...}}; anything else is quoted as it
// came, since another service's shape is not ours to guess at.
func errorText(body string) string {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &env) == nil && env.Error.Message != "" {
		return env.Error.Message
	}
	return body
}

// statusError turns a non-200 reply into the typed error its status calls for,
// so callers can tell a bad key, a throttle and an overload apart without
// reading prose.
func statusError(ep Endpoint, resp *http.Response, body string) error {
	label := ep.Label
	if label == "" {
		label = ep.Provider
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		// OpenRouter passes on the rejection of the provider that serves the model
		// as "HTTP <status>: <text>". A request that got that far was accepted on
		// its key, so blaming the key would send the user to re-enter a credential
		// that is fine; the way out is another model.
		if strings.HasPrefix(body, "HTTP ") {
			return &provider.APIError{
				Provider: ep.Provider,
				Status:   resp.StatusCode,
				Message:  fmt.Sprintf("The provider serving this model refused the request, though your %s API key was accepted (%s). Try another decision model.", label, body),
			}
		}
		return &provider.AuthError{
			Provider: ep.Provider,
			Status:   resp.StatusCode,
			Message:  fmt.Sprintf("%s rejected the API key (HTTP 401): %s", label, body),
			Hint:     fmt.Sprintf("Check the %s API key in Settings → Providers.", label),
		}
	case http.StatusPaymentRequired:
		return &provider.APIError{
			Provider: ep.Provider,
			Status:   resp.StatusCode,
			Message:  fmt.Sprintf("%s has no credits left for this request (HTTP 402): %s", label, body),
		}
	case http.StatusTooManyRequests:
		return &provider.RateLimitedError{
			RetryAfter: utils.ParseRateLimitHint(resp.Header, body),
			Message:    fmt.Sprintf("%s rate limit reached (HTTP 429): %s", label, body),
		}
	case statusOverloaded:
		return &provider.APIError{
			Provider:   ep.Provider,
			Status:     resp.StatusCode,
			RetryAfter: utils.ParseRateLimitHint(resp.Header, body),
			Message:    fmt.Sprintf("%s is overloaded (HTTP 529), try again shortly: %s", ep.Provider, body),
		}
	}
	return &provider.APIError{
		Provider:   ep.Provider,
		Status:     resp.StatusCode,
		RetryAfter: utils.ParseRateLimitHint(resp.Header, body),
		Message:    fmt.Sprintf("%s returned HTTP %d: %s", ep.Provider, resp.StatusCode, body),
	}
}
