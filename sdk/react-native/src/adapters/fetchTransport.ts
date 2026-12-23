/**
 * `GGIDTransport` over the global `fetch` (`HTTPTransport`).
 *
 * `redirect: 'manual'` is requested so that a 3xx `Location` can be read where
 * the runtime honours it (Node, browsers). React Native's XHR follows
 * redirects natively and fails on a custom scheme, which is why the SDK sends
 * the redirect-carrying hops through the browser session instead.
 *
 * `req.signal` (the client's request timeout) is passed through as `init.signal`
 * where the runtime's fetch takes one, so a timed-out call is released.
 */

import { encodeForm } from '../form';
import { asNetworkError } from '../errors';
import { GGIDHttpRequest, GGIDHttpResponse, GGIDTransport } from '../types';

type FetchLike = (input: string, init?: Record<string, unknown>) => Promise<{
  status: number;
  headers: { forEach(callback: (value: string, key: string) => void): void };
  text(): Promise<string>;
}>;

export function createFetchTransport(fetchImpl?: FetchLike): GGIDTransport {
  const fetchFn: FetchLike | undefined = fetchImpl ?? (globalThis as { fetch?: FetchLike }).fetch;
  if (!fetchFn) {
    throw new Error('No global fetch. Pass deps.transport with a GGIDTransport implementation.');
  }
  return {
    async request(req: GGIDHttpRequest): Promise<GGIDHttpResponse> {
      const headers: Record<string, string> = { ...(req.headers ?? {}) };
      let body: string | undefined;
      if (typeof req.body === 'string') {
        body = req.body;
      } else if (req.form) {
        body = encodeForm(req.form);
        if (!headerExists(headers, 'Content-Type')) headers['Content-Type'] = 'application/x-www-form-urlencoded';
      } else if (req.body !== undefined) {
        body = JSON.stringify(req.body);
        if (!headerExists(headers, 'Content-Type')) headers['Content-Type'] = 'application/json';
      }
      try {
        const init: Record<string, unknown> = {
          method: req.method,
          headers,
          body,
          redirect: 'manual',
        };
        // Aborted by the client when the request outlives `fetchTimeoutMs`.
        if (req.signal) init.signal = req.signal;
        const response = await fetchFn(req.url, init);
        const responseHeaders: Record<string, string> = {};
        response.headers.forEach((value, key) => {
          responseHeaders[key] = value;
        });
        return { status: response.status, headers: responseHeaders, body: await response.text() };
      } catch (error) {
        throw asNetworkError(error);
      }
    },
  };
}

function headerExists(headers: Record<string, string>, name: string): boolean {
  const lower = name.toLowerCase();
  return Object.keys(headers).some((key) => key.toLowerCase() === lower);
}
