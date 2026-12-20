/**
 * What the request timeout needs from the runtime - `setTimeout` and
 * `AbortController` - read off `globalThis` with local typings, so the SDK stays
 * `lib: ES2020` and nothing here is a dependency. React Native (Hermes) and
 * Node 16+ have both; where either is missing the timeout degrades to a timer
 * race, or is skipped.
 */

import { GGIDAbortSignal } from './types';

interface AbortControllerLike {
  readonly signal: GGIDAbortSignal;
  abort(reason?: unknown): void;
}

interface TimeoutGlobals {
  setTimeout?: (handler: () => void, ms: number) => unknown;
  clearTimeout?: (handle: unknown) => void;
  AbortController?: new () => AbortControllerLike;
}

const globals = globalThis as unknown as TimeoutGlobals;

/** An `AbortController` where the runtime has one; `undefined` where it has not. */
export function createAbortController(): AbortControllerLike | undefined {
  const Controller = globals.AbortController;
  if (typeof Controller !== 'function') return undefined;
  try {
    return new Controller();
  } catch {
    return undefined;
  }
}

/**
 * Calls `onTimeout` after `ms`; the returned function cancels it. Without a
 * timer in the runtime the callback never fires - the request then has no
 * timeout, which is the pre-timeout behaviour.
 */
export function afterMilliseconds(ms: number, onTimeout: () => void): () => void {
  if (typeof globals.setTimeout !== 'function') return () => undefined;
  const handle = globals.setTimeout(onTimeout, ms);
  return () => globals.clearTimeout?.(handle);
}
