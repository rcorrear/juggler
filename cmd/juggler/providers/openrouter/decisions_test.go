//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"juggler/cmd/juggler/providers/provider"
)

// decisionCatalog is a trimmed copy of what GET /models?output_modalities=decisions
// returns: a pinned model, an alias, an extraction-only entry that must be left
// out, a model that reports no window, and a model whose serving endpoint is
// smaller than its aggregate.
const decisionCatalog = `{"data":[
	{"id":"typesafe/jev-1.14","name":"TypeSafe: Jev 1.14","context_length":262144,"architecture":{"input_modalities":["text","image"]},"top_provider":{"context_length":262144},"endpoints":["/api/alpha/decisions"]},
	{"id":"~typesafe/jev-latest","name":"TypeSafe: Jev Latest","context_length":262144,"architecture":{"input_modalities":["text","image"]},"top_provider":{"context_length":262144},"endpoints":["/api/alpha/decisions"]},
	{"id":"cloudflare/clairic","context_length":65536,"architecture":{"input_modalities":["text"]},"top_provider":{"context_length":65536},"endpoints":["/api/alpha/extractions"]},
	{"id":"respan/span-01","context_length":0,"architecture":{"input_modalities":["text"]},"top_provider":{"context_length":0},"endpoints":["/api/alpha/decisions"]},
	{"id":"liquid/d1-ultra","context_length":65536,"architecture":{"input_modalities":["text"]},"top_provider":{"context_length":32768},"endpoints":["/api/alpha/decisions","/api/alpha/extractions"]},
	{"id":"vendor/chat","context_length":128000,"architecture":{"input_modalities":["text"]},"top_provider":{"context_length":128000},"endpoints":["/api/alpha/decisions"]}
]}`

const chatCatalog = `{"data":[
	{"id":"vendor/chat","name":"Vendor: Chat","context_length":128000,"top_provider":{"context_length":128000,"max_completion_tokens":16384}}
]}`

// fakeOpenRouter serves the chat and decision catalogs by query, as the real
// endpoint does, and records the requests it saw.
func fakeOpenRouter(t *testing.T, decisions func(w http.ResponseWriter)) (requests *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/models" && r.URL.Query().Get("output_modalities") == "decisions":
			decisions(w)
		case r.URL.Path == "/models":
			_, _ = io.WriteString(w, chatCatalog)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	orig := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = orig })
	return &seen
}

func TestListModelsAddsTheDecisionModels(t *testing.T) {
	requests := fakeOpenRouter(t, func(w http.ResponseWriter) { _, _ = io.WriteString(w, decisionCatalog) })

	infos, err := listModels(context.Background(), "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]provider.ModelInfo{}
	for _, info := range infos {
		if _, dup := byID[info.ID]; dup {
			t.Errorf("%s is listed twice", info.ID)
		}
		byID[info.ID] = info
	}

	if len(*requests) < 2 {
		t.Fatalf("requests = %v, want the chat list and the decision list", *requests)
	}

	// The chat model is untouched, and a decision catalog entry with the same id
	// does not turn it into a decision model or list it twice.
	if got := byID["vendor/chat"]; got.Decides || got.ContextWindow != 128000 {
		t.Errorf("chat model = %+v, want it left a chat model", got)
	}

	jev := byID["typesafe/jev-1.14"]
	if !jev.Decides || !jev.FromAPI || jev.ContextWindow != 262144 || jev.DisplayName != "TypeSafe: Jev 1.14" {
		t.Errorf("jev = %+v", jev)
	}
	if len(jev.InputModalities) != 2 {
		t.Errorf("jev input modalities = %v, want text and image", jev.InputModalities)
	}

	// An alias is offered like any other decision model.
	if alias := byID["~typesafe/jev-latest"]; !alias.Decides {
		t.Errorf("alias = %+v, want it offered as a decision model", alias)
	}

	// Extraction-only entries answer a different kind of request.
	if _, listed := byID["cloudflare/clairic"]; listed {
		t.Error("an extraction-only model was listed as a decision model")
	}

	// The serving endpoint's window, when smaller, is the one that holds.
	if got := byID["liquid/d1-ultra"]; got.ContextWindow != 32768 || !got.Decides {
		t.Errorf("liquid = %+v, want the serving window 32768", got)
	}

	// A model that states no window is left unknown, not given the chat default,
	// so admission fails closed instead of guessing.
	if got := byID["respan/span-01"]; got.ContextWindow != 0 || !got.Decides {
		t.Errorf("respan = %+v, want an unknown (zero) window", got)
	}
}

func TestListModelsSurvivesTheDecisionListFailing(t *testing.T) {
	fakeOpenRouter(t, func(w http.ResponseWriter) { http.Error(w, "boom", http.StatusInternalServerError) })

	infos, err := listModels(context.Background(), "key", nil)
	if err != nil {
		t.Fatalf("a failing decision list failed the whole listing: %v", err)
	}
	if len(infos) != 1 || infos[0].ID != "vendor/chat" || infos[0].Decides {
		t.Fatalf("infos = %+v, want just the chat model", infos)
	}
}

func TestRegisteredAsAProviderThatChatsAndDecides(t *testing.T) {
	Register()
	t.Cleanup(func() { provider.UnregisterProvider(Name) })

	info, ok := provider.GetProviderInfo(Name)
	if !ok {
		t.Fatal("not registered")
	}
	if !info.Decisions || info.DecisionOnly || !info.Chats() {
		t.Fatalf("info = %+v, want a provider that decides and still chats", info)
	}
	if info.ModelChats(true) || !info.ModelDecides(true) || !info.ModelChats(false) || info.ModelDecides(false) {
		t.Error("the per-model rule does not split OpenRouter's models by their mark")
	}
}

func TestDecidePostsToSystemOneWithTheModelAndKey(t *testing.T) {
	var path, auth string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = io.WriteString(w, `{"id":"gen-dec-1","model":"typesafe/jev-1.14-20261014","provider":"TypeSafe",
			"answers":{"safe":{"type":"noul","noul":0.97}},"usage":{"input_tokens":30,"output_tokens":2,"cost":0.00001}}`)
	}))
	t.Cleanup(srv.Close)

	Register()
	t.Cleanup(func() { provider.UnregisterProvider(Name) })
	p, err := provider.InitializeProvider(Name, provider.Config{
		APIKey: "or-key", Model: "~typesafe/jev-latest", BaseURL: srv.URL,
		ModelCapabilities: provider.ModelCapabilities{ContextWindowTokens: 262144},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := provider.Decide(context.Background(), p, provider.DecisionRequest{
		State:     "rm -rf build",
		Questions: []provider.Question{{ID: "safe", Kind: provider.QuestionYesNo, Instructions: "The command is safe to run"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if path != "/systemone" || auth != "Bearer or-key" {
		t.Errorf("request = %q with %q, want POST /systemone with the OpenRouter key", path, auth)
	}
	if body["model"] != "~typesafe/jev-latest" {
		t.Errorf("model sent = %v, want the alias as listed", body["model"])
	}
	if res.Answers["safe"].Probability != 0.97 || res.Model != "typesafe/jev-1.14-20261014" || res.Usage.Cost != 0.00001 {
		t.Errorf("result = %+v", res)
	}
}

func TestDecideReportsARefusalAndOpenRouterErrors(t *testing.T) {
	status, reply := http.StatusOK, `{"answers":{"safe":{"type":"refusal"}},"usage":{}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)

	Register()
	t.Cleanup(func() { provider.UnregisterProvider(Name) })
	p, err := provider.InitializeProvider(Name, provider.Config{
		APIKey: "k", Model: "typesafe/jev-1.14", BaseURL: srv.URL,
		ModelCapabilities: provider.ModelCapabilities{ContextWindowTokens: 262144},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := provider.DecisionRequest{State: "x", Questions: []provider.Question{{ID: "safe", Kind: provider.QuestionYesNo, Instructions: "i"}}}

	var refused *provider.DecisionRefusedError
	if _, err := provider.Decide(context.Background(), p, req); !errors.As(err, &refused) || refused.Question != "safe" {
		t.Errorf("a refusal gave %v, want a DecisionRefusedError for the question", err)
	}

	status, reply = http.StatusPaymentRequired, `{"error":{"code":402,"message":"Insufficient credits"}}`
	_, err = provider.Decide(context.Background(), p, req)
	if got := provider.ClassifyFailure(err).Kind; got != provider.FailureQuotaExhausted {
		t.Errorf("402 gave %v (classed %v), want quota exhausted", err, got)
	}
}
