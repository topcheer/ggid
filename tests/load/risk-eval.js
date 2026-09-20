import http from 'k6/http';
import { check, sleep } from 'k6';

export const options = {
  stages: [
    { duration: '30s', target: 20 },
    { duration: '1m', target: 100 },
    { duration: '30s', target: 200 },
    { duration: '1m', target: 200 },
    { duration: '30s', target: 0 },
  ],
  thresholds: {
    http_req_duration: ['p(95)<100'],
    http_req_failed: ['rate<0.02'],
  },
};

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const TOKEN = __ENV.AUTH_TOKEN || 'test-token';

export default function () {
  // (#954 R57) /api/v1/risk/evaluate is fail-closed: valid X-Tenant-ID
  // header required, user_id/session_id must be UUIDs. The old script used
  // a dead /policy-prefixed path with free-text ids and no tenant header.
  const pad = (n) => String(n).padStart(12, '0');
  const res = http.post(`${BASE}/api/v1/risk/evaluate`, JSON.stringify({
    user_id: `10000000-0000-4000-8000-${pad(__VU)}`,
    session_id: `20000000-0000-4000-8000-${pad(__ITER % 1000000)}`,
    context: {
      ip: `10.0.${__VU % 255}.${__ITER % 255}`,
      device_id: `dev-${__VU % 50}`,
    },
  }), {
    headers: {
      'Content-Type': 'application/json',
      'Authorization': `Bearer ${TOKEN}`,
      'X-Tenant-ID': __ENV.TENANT_ID || '11111111-1111-1111-1111-111111111111',
    },
  });

  check(res, {
    'status 200': (r) => r.status === 200,
    'has score': (r) => r.json('score') !== undefined,
  });
  sleep(0.1);
}
