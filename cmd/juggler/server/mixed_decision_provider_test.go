//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"juggler/cmd/juggler/core"
	"juggler/cmd/juggler/providers/provider"
	"juggler/cmd/juggler/server/handlers"
)

const mixedTestProvider = "decision-test-mixed"

// A provider that offers both kinds of model is the case the per-provider flags
// could not express: its models are told apart one by one, by the Decides mark.
// Each pairing below must come out the same on every route, so the rule is read
// from one place (ProviderInfo.ModelDecides / ModelChats) and these tests pin the
// routes to it.

// fakeMixed chats and decides.
type fakeMixed struct{ fakeDecider }

func (fakeMixed) Name() string { return mixedTestProvider }
func (fakeMixed) OpenConversation(context.Context, string) (provider.Conversation, error) {
	return nil, errors.New("not used")
}

func mixedStatus(models ...ModelWithContext) ProviderStatus {
	return ProviderStatus{Name: mixedTestProvider, Available: true, Decisions: true, ModelsWithContext: models}
}

func newMixedServer(t *testing.T, providers ...ProviderStatus) *Server {
	t.Helper()
	s := newDecisionServer(t, yesWith(1), providers...)
	provider.RegisterProvider(provider.ProviderInfo{
		Name:          mixedTestProvider,
		ConfigKeyName: "decision_test_mixed_api_key",
		Decisions:     true,
		ModelContextWindows: map[string]int{
			"vendor/decider-1": 1000,
		},
	}, func(provider.Config) (provider.Provider, error) {
		return fakeMixed{fakeDecider: fakeDecider{decide: yesWith(0.9)}}, nil
	})
	t.Cleanup(func() { provider.UnregisterProvider(mixedTestProvider) })
	creds, err := core.NewCredentialsStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := creds.SetAPIKey(mixedTestProvider, "key"); err != nil {
		t.Fatal(err)
	}
	return s
}

func mixedModels() ProviderStatus {
	return mixedStatus(
		ModelWithContext{ID: "vendor/chat", FromAPI: true},
		ModelWithContext{ID: "vendor/decider-1", Decides: true, FromAPI: true, ContextWindow: 1000},
	)
}

func TestMixedProviderModelsAreToldApartOneByOne(t *testing.T) {
	s := newMixedServer(t, mixedModels())

	if s.modelDecides(mixedTestProvider, "vendor/chat") {
		t.Error("a chat model of a mixed provider counted as a decision model")
	}
	if !s.modelDecides(mixedTestProvider, "vendor/decider-1") {
		t.Error("a marked model of a mixed provider did not count as a decision model")
	}
	// A model the live list does not carry is not known to decide, which fails
	// safe: it is refused as a decision model rather than assumed to be one.
	if s.modelDecides(mixedTestProvider, "vendor/unlisted") {
		t.Error("an unlisted model of a mixed provider counted as a decision model")
	}

	// Each matcher sees only its own kind, including by prefix.
	if id, ok := s.liveModelMatch(mixedTestProvider, "vendor/decider"); ok {
		t.Errorf("the chat matcher resolved a decision model by prefix: %q", id)
	}
	if id, ok := s.liveDecisionModelMatch(mixedTestProvider, "vendor/decider"); !ok || id != "vendor/decider-1" {
		t.Errorf("the decision matcher = %q, %v, want vendor/decider-1", id, ok)
	}
	if id, ok := s.liveDecisionModelMatch(mixedTestProvider, "vendor/chat"); ok {
		t.Errorf("the decision matcher resolved a chat model: %q", id)
	}
	if id, ok := s.liveModelMatch(mixedTestProvider, "vendor/chat"); !ok || id != "vendor/chat" {
		t.Errorf("the chat matcher = %q, %v, want vendor/chat", id, ok)
	}
}

func TestDefaultModelOfAMixedProviderIsNeverADecisionModel(t *testing.T) {
	// The decision model is listed first, so only the per-model skip keeps it from
	// being the provider's "first visible model".
	status := mixedStatus(ModelWithContext{ID: "a-decider", Decides: true, FromAPI: true}, ModelWithContext{ID: "b-chat", FromAPI: true})
	ref, ok := preferredAvailableModel([]ProviderStatus{status}, nil)
	if !ok || ref.Model != "b-chat" {
		t.Fatalf("got %+v, %v, want the chat model", ref, ok)
	}
	// Even a preferred-default hint cannot name one.
	ref, ok = preferredAvailableModel([]ProviderStatus{status}, func(string) []string { return []string{"a-decider"} })
	if !ok || ref.Model != "b-chat" {
		t.Fatalf("a default hint chose %+v, %v, want the chat model", ref, ok)
	}
	// A mixed provider with nothing but decision models cannot seed a conversation.
	only := mixedStatus(ModelWithContext{ID: "a-decider", Decides: true})
	if ref, ok := preferredAvailableModel([]ProviderStatus{only}, nil); ok {
		t.Fatalf("seeded a conversation on %+v with only decision models listed", ref)
	}
}

func TestOnboardingCountsOnlyAMixedProvidersChatModels(t *testing.T) {
	s := newMixedServer(t, mixedStatus(ModelWithContext{ID: "d", Decides: true}))
	if s.anyProviderAvailable() {
		t.Fatal("a mixed provider with only decision models counted as set up")
	}
	providers := []ProviderStatus{mixedStatus(ModelWithContext{ID: "d", Decides: true}, ModelWithContext{ID: "c"})}
	s.providersList.Store(&providers)
	if !s.anyProviderAvailable() {
		t.Fatal("a mixed provider with a chat model no longer counts")
	}
}

func TestSetDecisionModelOfAMixedProvider(t *testing.T) {
	s := newMixedServer(t, mixedModels())

	if rec := putDecisionModel(s, `{"provider":"`+mixedTestProvider+`","model":"vendor/decider-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT of a decision model = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := putDecisionModel(s, `{"provider":"`+mixedTestProvider+`","model":"vendor/chat"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("PUT of a chat model as the decision model = %d, want 400", rec.Code)
	}
	if stored, _ := s.decisionModelStore.Load(); stored.Model != "vendor/decider-1" {
		t.Errorf("stored %+v, want the decision model kept and the refused one not stored", stored)
	}

	ref, ok := s.resolveDecisionModel(context.Background())
	if !ok || ref.Model != "vendor/decider-1" {
		t.Fatalf("resolved %+v, %v", ref, ok)
	}
}

func TestChatRoutesRefuseAMixedProvidersDecisionModel(t *testing.T) {
	s := newMixedServer(t, mixedModels())
	defaults, _ := core.NewDefaultModelStore()
	cheap, _ := core.NewCheapModelStore()
	s.cheapModelStore = cheap
	api := handlers.NewModelPreferencesAPI(defaults, cheap, nil, nil).WithModelDecides(s.modelDecides)

	put := func(handle http.HandlerFunc, body string) int {
		rec := httptest.NewRecorder()
		handle(rec, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body)))
		return rec.Code
	}
	decideBody := `{"provider":"` + mixedTestProvider + `","model":"vendor/decider-1"}`
	chatBody := `{"provider":"` + mixedTestProvider + `","model":"vendor/chat"}`

	if code := put(api.HandleSetDefaultModel, decideBody); code != http.StatusBadRequest {
		t.Errorf("default model: PUT of a decision model = %d, want 400", code)
	}
	if code := put(api.HandleSetCheapModel, decideBody); code != http.StatusBadRequest {
		t.Errorf("cheap model: PUT of a decision model = %d, want 400", code)
	}
	if code := put(api.HandleSetDefaultModel, chatBody); code != http.StatusOK {
		t.Errorf("default model: PUT of a chat model = %d, want 200", code)
	}
	if code := put(api.HandleSetCheapModel, chatBody); code != http.StatusOK {
		t.Errorf("cheap model: PUT of a chat model = %d, want 200", code)
	}

	if _, err := s.resolveLLMCompleteModel(context.Background(), json.RawMessage(decideBody)); err == nil {
		t.Error("generateText accepted a decision model")
	}
	if ref, err := s.resolveLLMCompleteModel(context.Background(), json.RawMessage(chatBody)); err != nil || ref.Model != "vendor/chat" {
		t.Errorf("generateText refused a chat model: %+v, %v", ref, err)
	}

	// A pinned cheap model that is a decision model is not used even though its
	// provider is available: it would be sent a prompt it cannot answer.
	if err := cheap.Save(core.CheapModelSetting{ModelRef: core.ModelRef{Provider: mixedTestProvider, Model: "vendor/decider-1"}}); err != nil {
		t.Fatal(err)
	}
	if ref, ok := s.resolveCheapModel(context.Background(), core.ModelRef{}); ok {
		t.Errorf("resolved a decision model as the cheap model: %+v", ref)
	}

	// QuickComplete refuses one before opening anything.
	_, err := s.QuickComplete(context.Background(), QuickCompleteRequest{Model: core.ModelRef{Provider: mixedTestProvider, Model: "vendor/decider-1"}, Prompt: "hi"})
	if err == nil || !strings.Contains(err.Error(), "only answers decisions") {
		t.Errorf("QuickComplete on a decision model = %v, want it refused", err)
	}
}

func TestDecideRoutesRunAMixedProvidersDecisionModelOnly(t *testing.T) {
	s := newMixedServer(t, mixedModels())

	ok := postDecide(s, safeQuestion+`,"model":{"provider":"`+mixedTestProvider+`","model":"vendor/decider-1"}}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("decision model: status = %d: %s", ok.Code, ok.Body.String())
	}
	refused := postDecide(s, safeQuestion+`,"model":{"provider":"`+mixedTestProvider+`","model":"vendor/chat"}}`)
	if refused.Code != http.StatusBadRequest {
		t.Errorf("chat model: status = %d, want 400 (%s)", refused.Code, refused.Body.String())
	}

	_, err := s.QuickDecide(context.Background(), QuickDecideRequest{
		Model:   core.ModelRef{Provider: mixedTestProvider, Model: "vendor/chat"},
		Request: provider.DecisionRequest{State: "x", Questions: []provider.Question{{ID: "q", Kind: provider.QuestionYesNo, Instructions: "i"}}},
	})
	if err == nil || !strings.Contains(err.Error(), "does not make decisions") {
		t.Errorf("QuickDecide on a chat model = %v, want it refused", err)
	}
}
