// Chaos: provider A (mock-upstream) runs with FAIL_RATE=0.3; the gateway must fall back to provider B
// (ADR-003 breaker + ADR-006 retries) and keep the client-visible error rate under 1%.
//
//   MOCK_FAIL_RATE=0.3 docker compose -f infra/docker/compose.yml up -d --force-recreate mock-upstream
//   GW_KEY=gw_... k6 run infra/k6/chaos.js
//
// Contract: X-Gateway-Provider names the provider that actually served the response.
import http from 'k6/http';
import { check } from 'k6';
import { Rate, Counter } from 'k6/metrics';

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const KEY = __ENV.GW_KEY;
const MODEL = __ENV.MODEL || 'claude-sonnet-5-5';
const PRIMARY = __ENV.PRIMARY_PROVIDER || 'anthropic';

export const fellBack = new Rate('fallback_rate');
export const servedBy = new Counter('served_by_provider');

export const options = {
  scenarios: {
    chaos: {
      executor: 'constant-arrival-rate',
      rate: Number(__ENV.RPS || 100),
      timeUnit: '1s',
      duration: __ENV.DURATION || '1m',
      preAllocatedVUs: 50,
      maxVUs: 200,
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    fallback_rate: ['rate>0'], // the provider header must flip at least once
  },
};

export function setup() {
  if (!KEY) throw new Error('GW_KEY env is required (make seed-key)');
}

export default function () {
  const res = http.post(
    `${BASE}/v1/messages`,
    JSON.stringify({ model: MODEL, max_tokens: 32, messages: [{ role: 'user', content: 'chaos' }] }),
    { headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${KEY}` } },
  );
  const provider = res.headers['X-Gateway-Provider'] || 'none';
  servedBy.add(1, { provider });
  fellBack.add(provider !== PRIMARY && res.status === 200);
  check(res, {
    'status 200': (r) => r.status === 200,
    'has provider header': (r) => r.headers['X-Gateway-Provider'] !== undefined,
  });
}
