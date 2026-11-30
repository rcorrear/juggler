//     ▄▄ ▄▄ ▄▄  ▄▄▄▄  ▄▄▄▄ ▄▄    ▄▄▄▄▄ ▄▄▄▄
//     ██ ██ ██ ██ ▄▄ ██ ▄▄ ██    ██▄▄  ██▄█▄   Copyright (c) 2026 Julian Storer
//   ▄▄█▀ ▀███▀ ▀███▀ ▀███▀ ██▄▄▄ ██▄▄▄ ██ ██   AGPL-3.0-or-later - see LICENSE

/**
 * Client-side mirror of the server-pushed provider/model list. The server
 * computes the list at startup and on every credential change, then broadcasts
 * it over the `providers-update` WebSocket event; this module owns the
 * subscription and exposes a synchronous `get()` plus a `waitForFirst()` for
 * callers that need to block until the first push arrives.
 */

import wsService from './websocket.js';
import { fetchJson } from './http.js';
import { apiUrl } from '../utils/api-url.js';
import { t } from '../../sdk/lib/i18n.js';

/** `windowAssumed` marks a provider-wide fallback window (the server reported none and no catalogue entry knew the model); `providerContextWindow` is present only when the user overrode the window. `decides` marks a model that answers decision requests and cannot chat, which a provider offering both kinds sets on the models that decide. */
/** @typedef {{ id: string, contextWindow: number, maxOutputTokens: number, fromAPI: boolean, windowAssumed?: boolean, providerContextWindow?: number|null, inputModalities?: string[], streamsLiveUsage?: boolean, decides?: boolean }} ModelWithContext */
/** `spawnsLocalProcess` marks a provider Juggler runs as a subprocess in the conversation's own directory (the CLI agents), so it can only serve a workspace this machine can spawn into. */
/** `switchTo` names a provider better suited to the server this one is pointed at (LocalAI aimed at LM Studio), for the UI to offer the switch. */
/** @typedef {{ provider: string, displayName: string, reason: string }} ProviderSwitch */
/** `decisions` marks a provider whose models answer decision requests (yes/no, choice and score questions) and `decisionOnly` one that cannot hold a conversation, so no chat picker may offer its models. Both are absent for a provider that only chats. */
/** @typedef {{ name: string, displayName: string, description: string, authType: string, authSource?: string, authHint?: string, configKeyName: string, envVarName: string, apiKeyURL: string, keySource: string, available: boolean, spawnsLocalProcess?: boolean, decisions?: boolean, decisionOnly?: boolean, switchTo?: ProviderSwitch, modelsWithContext: ModelWithContext[] }} Provider */

/**
 * What the chat/decision rule reads of a provider and of its models. Structural,
 * so the cache's full `Provider` and the model picker's narrower provider both
 * fit, and so does a copy carrying fewer models.
 * @typedef {{ decides?: boolean }} KindedModel
 * @typedef {{ decisions?: boolean, decisionOnly?: boolean, modelsWithContext?: KindedModel[] }} KindedProvider
 */

/** @type {Provider[]} */
let _cache = [];
let _hasReceived = false;
let _ready = false;
/** @type {Array<(list: Provider[]) => void>} */
const _waiters = [];
/** @type {Array<(list: Provider[]) => void>} */
const _readyWaiters = [];

// Page-lifetime subscriptions, never released by design: this module IS the
// page's providers cache, and lives exactly as long as the socket it listens to.
wsService.on('providers-update', (/** @type {unknown} */ data) => {
  _cache = /** @type {Provider[]} */ (Array.isArray(data) ? data : []);
  _hasReceived = true;
  const pending = _waiters.splice(0);
  for (const fn of pending) fn(_cache);
});

// Emitted right after each 'providers-update' with whether that snapshot is the
// settled, post-compute list. The connect seed arrives with ready=false (its
// availability isn't computed yet); the first real refresh arrives with ready=true.
wsService.on('providers-ready', (/** @type {unknown} */ ready) => {
  if (ready !== true) return;
  _ready = true;
  const pending = _readyWaiters.splice(0);
  for (const fn of pending) fn(_cache);
});

/**
 * Whether one model of a provider answers decision requests. The same rule as
 * the server's (`ProviderInfo.ModelDecides`): every model of a decision-only
 * provider, and the models a provider that offers both kinds marked `decides`.
 * A provider that does not offer decisions has none, whatever its models say.
 * @param {KindedProvider} provider - The provider the model belongs to.
 * @param {KindedModel} model - The model.
 * @returns {boolean} True for a decision model.
 */
export function modelDecides(provider, model) {
  return !!provider.decisions && (!!provider.decisionOnly || !!model.decides);
}

/**
 * Whether one model of a provider can hold a conversation: its provider chats
 * and the model is not one of the provider's deciding ones.
 * @param {KindedProvider} provider - The provider the model belongs to.
 * @param {KindedModel} model - The model.
 * @returns {boolean} True for a model a conversation may use.
 */
function modelChats(provider, model) {
  return !provider.decisionOnly && !model.decides;
}

/**
 * The provider as a chat picker may offer it: only the models that can chat,
 * or null when it has none. A provider that loses nothing is returned as it is,
 * so callers can tell by identity that nothing was removed.
 * @template {KindedProvider} P
 * @param {P} provider - A published provider.
 * @returns {P | null} The provider with its chat models, or null.
 */
export function chatView(provider) {
  const all = provider.modelsWithContext ?? [];
  const kept = all.filter((m) => modelChats(provider, m));
  if (kept.length === all.length) return provider.decisionOnly ? null : provider;
  return kept.length ? { ...provider, modelsWithContext: kept } : null;
}

/**
 * The provider as the decision-model picker may offer it: only the models that
 * decide, or null when it has none.
 * @template {KindedProvider} P
 * @param {P} provider - A published provider.
 * @returns {P | null} The provider with its decision models, or null.
 */
export function decisionView(provider) {
  if (!provider.decisions) return null;
  const all = provider.modelsWithContext ?? [];
  const kept = all.filter((m) => modelDecides(provider, m));
  if (kept.length === all.length) return provider;
  return kept.length ? { ...provider, modelsWithContext: kept } : null;
}

/**
 * Apply a view to a provider list, dropping the providers it returns null for.
 * @template {KindedProvider} P
 * @param {P[]} providers - Published providers.
 * @param {(p: P) => P | null} view - chatView or decisionView.
 * @returns {P[]} The providers as that view shows them.
 */
export function viewOf(providers, view) {
  /** @type {P[]} */
  const out = [];
  for (const p of providers) {
    const shown = view(p);
    if (shown) out.push(shown);
  }
  return out;
}

const providersCache = {
  /**
   * Latest provider list. Returns `[]` until the first push arrives — most
   * callers should prefer `waitForFirst()` when they need a populated list
   * at startup.
   * @returns {Provider[]} Current cached providers.
   */
  get() {
    return _cache;
  },

  /**
   * The providers as a picker that chooses a model to chat with may offer them:
   * a decision model cannot hold a conversation, so the decision-only providers
   * are left out and so are the decision models of a provider that also chats.
   * @returns {Provider[]} Current cached providers, with only their chat models.
   */
  getChat() {
    return viewOf(providersCache.get(), chatView);
  },

  /**
   * The providers as the picker that chooses a decision model may offer them:
   * only the models that answer decision requests.
   * @returns {Provider[]} Current cached providers, with only their decision models.
   */
  getDecision() {
    return viewOf(providersCache.get(), decisionView);
  },

  /**
   * Resolves with the list once at least one push has been observed.
   * Resolves immediately if a push has already arrived.
   * @returns {Promise<Provider[]>} Promise that resolves with the cached list.
   */
  waitForFirst() {
    if (_hasReceived) return Promise.resolve(_cache);
    return new Promise((resolve) => {
      _waiters.push(resolve);
    });
  },

  /**
   * Resolves with the list once a *settled* snapshot has arrived — i.e. after the
   * server's first provider refresh has computed real availability, not the
   * pre-compute connect seed. Callers that branch on `hasAvailableProvider()`
   * (e.g. first-run onboarding) must use this, not `waitForFirst()`, or they'll
   * read the empty seed and conclude no provider is configured. Resolves
   * immediately once a ready snapshot has been observed.
   * @returns {Promise<Provider[]>} Promise that resolves with the settled list.
   */
  waitForReady() {
    if (_ready) return Promise.resolve(_cache);
    return new Promise((resolve) => {
      _readyWaiters.push(resolve);
    });
  },

  /**
   * Whether the first push has arrived. Useful for tests that want to
   * branch on cache state without subscribing.
   * @returns {boolean} True once any providers-update has been observed.
   */
  hasReceived() {
    return _hasReceived;
  },

  /**
   * Whether a settled snapshot has arrived — the synchronous form of
   * `waitForReady()`. Until it has, the list may be the connect seed, whose
   * emptiness says nothing about what is configured.
   * @returns {boolean} True once a ready providers-update has been observed.
   */
  isReady() {
    return _ready;
  },

  /**
   * Whether at least one provider is currently usable — enabled with a working
   * credential and at least one listable model. This is the "can the user
   * actually send a message" signal, distinct from `hasReceived()` (did any
   * push arrive) and from the raw list length (which counts unavailable
   * providers too). A decision-only provider does not count: it cannot answer a
   * message, so a user with only a decision model still needs a chat provider.
   * @returns {boolean} True if some provider can serve a model right now.
   */
  hasAvailableProvider() {
    return providersCache.getChat().some((p) => p.available && (p.modelsWithContext?.length ?? 0) > 0);
  },

  /**
   * Ask the server to look at every provider again. It answers once a
   * recomputation that began after the request is published — the same list
   * the providers-update push carries to every client — so the answer reflects
   * whatever changed before asking.
   * @returns {Promise<any[]>} The recomputed provider list.
   */
  async refresh() {
    const result = await fetchJson(apiUrl('/providers/refresh'), { method: 'POST', errorPrefix: t('Provider refresh failed') });
    const providers = /** @type {any} */ (result)?.providers;
    return Array.isArray(providers) ? providers : [];
  },

  /**
   * Move from a provider to the one its `switchTo` names. The server asks the
   * provider again before acting, carries the user's per-model settings across,
   * turns the old provider off and the new one on, and republishes the list.
   * @param {string} from - Name of the provider being left.
   * @returns {Promise<string>} Name of the provider switched to.
   */
  async switchProvider(from) {
    const result = await fetchJson(apiUrl('/providers/switch'), {
      method: 'POST',
      body: { from },
      // i18n-ignore: never shown; both callers show only the server's detail (httpErrorText)
      errorPrefix: "Couldn't switch provider",
    });
    return /** @type {any} */ (result)?.provider || '';
  }
};

export default providersCache;
