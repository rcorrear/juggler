//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

package openrouter

import (
	"context"
	"slices"

	"juggler/cmd/juggler/providers/openaibase"
	"juggler/cmd/juggler/providers/provider"
	"juggler/cmd/juggler/providers/systemone"
	"juggler/cmd/juggler/providers/utils"
)

// decisionsEndpoint is the path a catalog entry lists when it accepts decision
// requests. OpenRouter serves the same models, with the same request and answer,
// at /systemone as well (the TypeSafe-compatible path Decide uses), but its
// catalog names only this one, so it is the test of "is a decision model".
// An entry that lists only /api/alpha/extractions answers a different kind of
// request and is left out.
const decisionsEndpoint = "/api/alpha/decisions"

// decide answers a decision request for one of OpenRouter's decision models.
//
// It posts to /systemone rather than the alpha /decisions path: both take the
// same body and return the same answers, and /systemone is the stable,
// TypeSafe-compatible contract. Both accept the vendor-prefixed ids the catalog
// lists, and an alias such as "~typesafe/jev-latest".
func decide(ctx context.Context, call openaibase.DecideCall, req provider.DecisionRequest) (provider.DecisionResult, error) {
	return systemone.Decide(ctx, systemone.Endpoint{
		BaseURL:  call.BaseURL,
		APIKey:   call.Credential,
		Headers:  call.Headers,
		Provider: Name,
		Label:    "OpenRouter",
	}, call.Model, req)
}

// listDecisionModels returns OpenRouter's decision models as model entries
// marked Decides, skipping any id already in have.
//
// They are not in the default /models listing, which is text-output models only,
// so this asks for them by output modality. Soft-fail throughout, like presets:
// they are an addition to the model list, so an error here leaves the chat models
// intact rather than failing the whole listing.
//
// The window is the serving endpoint's when it is the smaller of the two, as for
// a chat model. A model that reports none is left at zero rather than given the
// provider's chat default: admission fails closed on an unknown window, which is
// the right answer for a model whose limit nobody has stated, and the user can
// still set one in the model's limits.
//
// Aliases ("~vendor/model-latest") are listed like any other entry. They move to
// a newer build when the vendor ships one, and a threshold tuned against one build
// is not guaranteed to hold on the next; that is the caller's to manage.
func listDecisionModels(ctx context.Context, apiKey string, headers map[string]string, have []provider.ModelInfo) []provider.ModelInfo {
	var parsed openRouterModelsResponse
	if err := utils.GetJSON(ctx, baseURL+"/models?output_modalities=decisions", utils.JSONGetOptions{
		Bearer:  apiKey,
		Headers: headers,
		Label:   "OpenRouter /models (decisions)",
	}, &parsed); err != nil {
		return nil
	}

	seen := make(map[string]struct{}, len(have)+len(parsed.Data))
	for _, info := range have {
		seen[info.ID] = struct{}{}
	}

	var infos []provider.ModelInfo
	for _, m := range parsed.Data {
		if m.ID == "" || !slices.Contains(m.Endpoints, decisionsEndpoint) {
			continue
		}
		if _, dup := seen[m.ID]; dup {
			continue
		}
		seen[m.ID] = struct{}{}

		window := m.ContextLength
		if served := m.TopProvider.ContextLength; served > 0 && (window <= 0 || served < window) {
			window = served
		}
		var inputModalities []string
		if slices.Contains(m.Architecture.InputModalities, "image") {
			inputModalities = []string{"text", "image"}
		}
		infos = append(infos, provider.ModelInfo{
			ID:              m.ID,
			DisplayName:     utils.FirstNonEmpty(m.Name, utils.ModelDisplayName(m.ID)),
			ContextWindow:   max(window, 0),
			FromAPI:         true,
			Decides:         true,
			InputModalities: inputModalities,
		})
	}
	return infos
}
