/**
 * `application/x-www-form-urlencoded` with Go `url.Values` semantics - what
 * the server's `Encode` / `ParseQuery` do, and what `APIClient.FormCoding`
 * and `AuthorizationCodeFlow.locationQuery` port: `+` is a space, keys are
 * sorted, everything but `A-Za-z0-9-._~` is percent-encoded.
 */

import { utf8Decode, utf8Encode } from './base64url';

const UNRESERVED = /[A-Za-z0-9\-._~]/;
const HEX = '0123456789ABCDEF';

/** Go `url.QueryEscape`: space -> `+`, unreserved characters as is, everything else `%XX` (uppercase). */
export function formEscape(value: string): string {
  let out = '';
  for (const byte of utf8Encode(value)) {
    const ch = String.fromCharCode(byte);
    if (ch === ' ') out += '+';
    else if (byte < 0x80 && UNRESERVED.test(ch)) out += ch;
    else out += '%' + HEX[byte >> 4] + HEX[byte & 0x0f];
  }
  return out;
}

/** Go `url.QueryUnescape`: `+` -> space, then percent-decoding. A bad escape is left as is. */
export function formDecode(value: string): string {
  const bytes: number[] = [];
  let i = 0;
  while (i < value.length) {
    const ch = value[i];
    if (ch === '+') {
      bytes.push(0x20);
      i += 1;
    } else if (ch === '%' && i + 2 < value.length + 0 && isHex(value[i + 1]) && isHex(value[i + 2])) {
      bytes.push(parseInt(value.slice(i + 1, i + 3), 16));
      i += 3;
    } else {
      for (const b of utf8Encode(ch)) bytes.push(b);
      i += 1;
    }
  }
  return utf8Decode(Uint8Array.from(bytes));
}

/** `url.Values.Encode`: keys sorted, every value escaped; `undefined` values are left out. */
export function encodeForm(form: Record<string, string | undefined>): string {
  return Object.keys(form)
    .filter((key) => form[key] !== undefined)
    .sort()
    .map((key) => `${formEscape(key)}=${formEscape(form[key] as string)}`)
    .join('&');
}

/** Parse a query string (without the leading `?`) with `url.ParseQuery` semantics; later keys win. */
export function parseForm(query: string): Record<string, string> {
  const result: Record<string, string> = {};
  for (const pair of query.split('&')) {
    if (pair.length === 0) continue;
    const eq = pair.indexOf('=');
    const rawKey = eq < 0 ? pair : pair.slice(0, eq);
    const rawValue = eq < 0 ? '' : pair.slice(eq + 1);
    result[formDecode(rawKey)] = formDecode(rawValue);
  }
  return result;
}

/** Query parameters of a URL, decoded like a form. Everything from `#` on is dropped. */
export function parseQuery(url: string): Record<string, string> {
  const hash = url.indexOf('#');
  const withoutFragment = hash >= 0 ? url.slice(0, hash) : url;
  const start = withoutFragment.indexOf('?');
  if (start < 0) return {};
  return parseForm(withoutFragment.slice(start + 1));
}

/** Fragment parameters of a URL (`access_token=...&state=...`), decoded like a form. */
export function parseFragment(url: string): Record<string, string> {
  const hash = url.indexOf('#');
  if (hash < 0) return {};
  const fragment = url.slice(hash + 1);
  const question = fragment.indexOf('?');
  return parseForm(question >= 0 ? fragment.slice(question + 1) : fragment);
}

function isHex(ch: string): boolean {
  return /[0-9a-fA-F]/.test(ch);
}
