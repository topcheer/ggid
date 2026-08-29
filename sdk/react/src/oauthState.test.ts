import { test } from 'node:test';
import assert from 'node:assert/strict';
import { generateOAuthState, validateOAuthState } from './oauthState.ts';

test('generateOAuthState returns unique non-empty values', () => {
  const a = generateOAuthState();
  const b = generateOAuthState();
  assert.ok(typeof a === 'string' && a.length > 0);
  assert.notEqual(a, b, 'two consecutive states must differ');
});

test('#1 regression: missing expected state rejects (no stored state)', () => {
  assert.equal(validateOAuthState(null, 'some-state'), false);
  assert.equal(validateOAuthState(undefined, 'some-state'), false);
});

test('#1 regression: missing received state rejects (no state in callback URL)', () => {
  assert.equal(validateOAuthState('some-state', undefined), false);
  assert.equal(validateOAuthState('some-state', ''), false);
});

test('#1 regression: attacker state does not match victim stored state', () => {
  assert.equal(validateOAuthState('victim-state-123', 'attacker-state-999'), false);
});

test('valid round-trip state accepts', () => {
  const state = generateOAuthState();
  assert.equal(validateOAuthState(state, state), true);
});
