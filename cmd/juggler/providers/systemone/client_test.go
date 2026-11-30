//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

package systemone

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"juggler/cmd/juggler/providers/provider"
)

func endpoint(t *testing.T, handler http.HandlerFunc) Endpoint {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return Endpoint{BaseURL: srv.URL + "/api/v1/", APIKey: "or-key", Provider: "openrouter", Label: "OpenRouter"}
}

func yesNo() provider.DecisionRequest {
	return provider.DecisionRequest{State: "x", Questions: []provider.Question{{ID: "q", Kind: provider.QuestionYesNo, Instructions: "i"}}}
}

func TestDecidePostsToSystemOneAndReadsOpenRouterExtras(t *testing.T) {
	var path, auth string
	ep := endpoint(t, func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"id":"gen-dec-1","model":"typesafe/jev-1.14-20261014","provider":"TypeSafe",
			"answers":{"q":{"type":"noul","noul":0.98}},
			"usage":{"input_tokens":275,"output_tokens":20,"cost":0.00003,"is_byok":false}}`)
	})

	res, err := Decide(context.Background(), ep, "typesafe/jev-1.14", yesNo())
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/v1/systemone" || auth != "Bearer or-key" {
		t.Errorf("request went to %q with %q", path, auth)
	}
	if res.Answers["q"].Probability != 0.98 {
		t.Errorf("answer = %+v", res.Answers["q"])
	}
	if res.Model != "typesafe/jev-1.14-20261014" {
		t.Errorf("served model = %q, want the dated build", res.Model)
	}
	if res.Usage.InputTokens != 275 || res.Usage.OutputTokens != 20 || res.Usage.Cost != 0.00003 {
		t.Errorf("usage = %+v", res.Usage)
	}
}

func TestDecideTurnsARefusalIntoATypedError(t *testing.T) {
	ep := endpoint(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"answers":{"q":{"type":"refusal"}},"usage":{}}`)
	})
	_, err := Decide(context.Background(), ep, "m", yesNo())
	var refused *provider.DecisionRefusedError
	if !errors.As(err, &refused) || refused.Question != "q" || refused.Provider != "openrouter" {
		t.Fatalf("err = %v, want a DecisionRefusedError for question q", err)
	}
}

func TestDecideExplainsStatuses(t *testing.T) {
	respond := func(status int, body string) error {
		ep := endpoint(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		})
		_, err := Decide(context.Background(), ep, "m", yesNo())
		return err
	}

	err := respond(http.StatusPaymentRequired, `{"error":{"code":402,"message":"Insufficient credits"}}`)
	var api *provider.APIError
	if !errors.As(err, &api) || api.Status != 402 || !strings.Contains(err.Error(), "Insufficient credits") || !strings.Contains(err.Error(), "OpenRouter") {
		t.Errorf("402 gave %v, want a credits message unwrapped from the envelope", err)
	}
	if got := provider.ClassifyFailure(err).Kind; got != provider.FailureQuotaExhausted {
		t.Errorf("402 classed %v, want quota exhausted", got)
	}

	var auth *provider.AuthError
	err = respond(http.StatusUnauthorized, `{"error":{"code":401,"message":"No auth credentials found"}}`)
	if !errors.As(err, &auth) || !strings.Contains(auth.Hint, "OpenRouter") || !strings.Contains(err.Error(), "No auth credentials found") {
		t.Errorf("401 gave %v, want an AuthError naming OpenRouter", err)
	}

	// The exact reply a model whose serving provider refused OpenRouter's request
	// came back with. The key was accepted, so this is not an AuthError and must
	// not send the user to re-enter it.
	err = respond(http.StatusUnauthorized, `{"error":{"message":"HTTP 401: Identity Edge route authentication policy requires an accepted credential","code":401}}`)
	if errors.As(err, &auth) {
		t.Errorf("a provider-side 401 was reported as a rejected key: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "Identity Edge route authentication policy") || !strings.Contains(err.Error(), "was accepted") || !strings.Contains(err.Error(), "another decision model") {
		t.Errorf("a provider-side 401 gave %v, want the provider's words, that the key was accepted, and the way out", err)
	}

	err = respond(http.StatusBadRequest, `not json at all`)
	if err == nil || !strings.Contains(err.Error(), "not json at all") {
		t.Errorf("a body that is not an envelope must be quoted as it came: %v", err)
	}
}
