// Load test: 500 RPS non-streaming (constant arrival rate) for 2 min, plus 50 VUs streaming in parallel.
// Target is the gateway in front of the mock upstream (infra/docker/compose.yml).
//
//   GW_KEY=gw_... k6 run infra/k6/load.js
//   env: BASE_URL (http://localhost:8080), GW_KEY (required), RPS (500), DURATION (2m), STREAM_VUS (50), MODEL
import http from 'k6/http';
import { check } from 'k6';
import { Trend, Counter } from 'k6/metrics';

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const KEY = __ENV.GW_KEY;
const MODEL = __ENV.MODEL || 'claude-sonnet-5-5';
const DURATION = __ENV.DURATION || '2m';
const RPS = Number(__ENV.RPS || 500);
const STREAM_VUS = Number(__ENV.STREAM_VUS || 50);

// Overhead = total request time - time the gateway spent waiting on the upstream.
// Contract: the gateway sets X-Gateway-Upstream-Ms on every proxied response.
export const overhead = new Trend('gateway_overhead_ms', true);
export const missingHeader = new Counter('missing_upstream_header');

export const options = {
  scenarios: {
    nonstream: {
      executor: 'constant-arrival-rate',
      rate: RPS,
      timeUnit: '1s',
      duration: DURATION,
      preAllocatedVUs: 100,
      maxVUs: 400,
      exec: 'nonstream',
    },
    stream: {
      executor: 'constant-vus',
      vus: STREAM_VUS,
      duration: DURATION,
      exec: 'stream',
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    gateway_overhead_ms: ['p(99)<15'],
    'http_req_duration{scenario:nonstream}': ['p(99)<250'],
  },
};

const headers = {
  'Content-Type': 'application/json',
  Authorization: `Bearer ${KEY}`,
};

function body(stream) {
  return JSON.stringify({
    model: MODEL,
    max_tokens: 64,
    stream,
    messages: [{ role: 'user', content: `ping ${__VU}-${__ITER}` }],
  });
}

function record(res) {
  const up = res.headers['X-Gateway-Upstream-Ms'];
  if (up === undefined) {
    missingHeader.add(1);
  } else {
    overhead.add(Math.max(0, res.timings.duration - Number(up)));
  }
}

export function nonstream() {
  const res = http.post(`${BASE}/v1/messages`, body(false), { headers, tags: { scenario: 'nonstream' } });
  check(res, { 'status 200': (r) => r.status === 200 });
  record(res);
}

export function stream() {
  const res = http.post(`${BASE}/v1/messages`, body(true), { headers, tags: { scenario: 'stream' } });
  check(res, {
    'status 200': (r) => r.status === 200,
    'is SSE': (r) => (r.headers['Content-Type'] || '').startsWith('text/event-stream'),
    'has message_stop': (r) => r.body && r.body.includes('message_stop'),
  });
}

export function setup() {
  if (!KEY) throw new Error('GW_KEY env is required (make seed-key)');
}
