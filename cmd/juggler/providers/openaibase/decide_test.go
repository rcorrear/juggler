//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

package openaibase

import (
	"context"
	"testing"

	"juggler/cmd/juggler/providers/provider"
)

func decideOverrideProbe(got *DecideCall) func(context.Context, DecideCall, provider.DecisionRequest) (provider.DecisionResult, error) {
	return func(_ context.Context, call DecideCall, req provider.DecisionRequest) (provider.DecisionResult, error) {
		*got = call
		answers := map[string]provider.Answer{}
		for _, q := range req.Questions {
			answers[q.ID] = provider.Answer{Kind: q.Kind, Probability: 0.8}
		}
		return provider.DecisionResult{Answers: answers}, nil
	}
}

// A descriptor that supplies DecideOverride is a provider that chats and decides,
// and one that does not must never be taken for one: a method on the shared
// client would make every OpenAI-compatible provider claim decisions.
func TestRegisterOffersDecisionsOnlyWhenTheDescriptorCan(t *testing.T) {
	var got DecideCall
	withDecide := "openaibase-decides-" + t.Name()
	without := "openaibase-no-decisions-" + t.Name()
	Register(Descriptor{Name: withDecide, BaseURL: "https://example.test/v1", ContextWindowFn: func(string) (int, int) { return 2000, 200 }, DecideOverride: decideOverrideProbe(&got)})
	Register(Descriptor{Name: without, BaseURL: "https://example.test/v1", ContextWindowFn: func(string) (int, int) { return 2000, 200 }})
	t.Cleanup(func() {
		provider.UnregisterProvider(withDecide)
		provider.UnregisterProvider(without)
	})

	info, _ := provider.GetProviderInfo(withDecide)
	if !info.Decisions || info.DecisionOnly || !info.Chats() {
		t.Errorf("info = %+v, want a provider that decides and still chats", info)
	}
	if plain, _ := provider.GetProviderInfo(without); plain.Decisions {
		t.Errorf("a descriptor with no DecideOverride was registered as deciding: %+v", plain)
	}

	cfg := func() provider.Config {
		return provider.Config{APIKey: "key-1", Model: "vendor/decider", Headers: map[string]string{"X-Test": "1"}, ModelCapabilities: provider.ModelCapabilities{ContextWindowTokens: 1000}}
	}
	deciding, err := provider.InitializeProvider(withDecide, cfg())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.As[provider.ConversationProvider](deciding); !ok {
		t.Error("a deciding provider no longer chats")
	}
	res, err := provider.Decide(context.Background(), deciding, provider.DecisionRequest{
		State: "x", Questions: []provider.Question{{ID: "q", Kind: provider.QuestionYesNo, Instructions: "i"}},
	})
	if err != nil || res.Answers["q"].Probability != 0.8 {
		t.Fatalf("Decide = %+v, %v", res, err)
	}
	if got.Model != "vendor/decider" || got.Credential != "key-1" || got.BaseURL != "https://example.test/v1" || got.Headers["X-Test"] != "1" {
		t.Errorf("the override was told %+v, want the client's model, credential, endpoint and headers", got)
	}

	plain, err := provider.InitializeProvider(without, cfg())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.As[provider.Decider](plain); ok {
		t.Error("a provider with no DecideOverride exposes a Decider")
	}
}

// The decision capability must survive the usage wrapper a descriptor with
// UsageStatsOverride gets, and the usage capability must survive the decision
// one, since OpenRouter has both.
func TestRegisterKeepsUsageAndDecisionsTogether(t *testing.T) {
	var got DecideCall
	name := "openaibase-both-" + t.Name()
	Register(Descriptor{
		Name: name, BaseURL: "https://example.test/v1", ContextWindowFn: func(string) (int, int) { return 2000, 200 },
		DecideOverride: decideOverrideProbe(&got),
		UsageStatsOverride: func(context.Context, string, map[string]string) (provider.UsageStats, error) {
			return provider.UsageStats{}, nil
		},
	})
	t.Cleanup(func() { provider.UnregisterProvider(name) })

	p, err := provider.InitializeProvider(name, provider.Config{APIKey: "k", Model: "m", ModelCapabilities: provider.ModelCapabilities{ContextWindowTokens: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.As[provider.Decider](p); !ok {
		t.Error("the decision capability was lost")
	}
	if _, ok := provider.As[provider.UsageStatsProvider](p); !ok {
		t.Error("the usage capability was lost")
	}
	if _, ok := provider.As[provider.ConversationProvider](p); !ok {
		t.Error("chat was lost")
	}
}
