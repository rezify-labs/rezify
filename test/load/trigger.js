// Transactional triggers at a constant rate, each to one random seeded phone.
// Run by cmd/rezify-load (scenario transactional), which passes BASE, KEY, ENV, RATE,
// DURATION and PHONES.
import http from 'k6/http';
import { Counter } from 'k6/metrics';

const accepted = new Counter('accepted');
const serverErrors = new Counter('server_errors');

export const options = {
  scenarios: {
    triggers: {
      executor: 'constant-arrival-rate',
      rate: Number(__ENV.RATE),
      timeUnit: '1s',
      duration: __ENV.DURATION,
      preAllocatedVUs: Math.max(50, Number(__ENV.RATE)),
      maxVUs: Math.max(200, Number(__ENV.RATE) * 4),
    },
  },
  discardResponseBodies: true,
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)'],
};

const url = `${__ENV.BASE}/v1/environments/${__ENV.ENV}/notifications`;
const params = { headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${__ENV.KEY}` } };

export default function () {
  const phone = 1 + Math.floor(Math.random() * Number(__ENV.PHONES));
  const body = JSON.stringify({
    audience: { subscribers: { externalIds: [`load-${phone}`] } },
    content: { title: 'Your code', body: 'Transactional load test' },
    lane: 'LANE_TRANSACTIONAL',
  });
  const r = http.post(url, body, params);
  if (r.status === 200) accepted.add(1);
  if (r.status >= 500) serverErrors.add(1);
}
