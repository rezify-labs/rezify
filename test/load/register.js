// Device registrations at a constant rate, each a new subscriber and token.
// Run by cmd/rezify-load (scenario register), which passes BASE, KEY, ENV, RATE and DURATION.
import http from 'k6/http';
import exec from 'k6/execution';
import { Counter } from 'k6/metrics';

const accepted = new Counter('accepted');
const serverErrors = new Counter('server_errors');

export const options = {
  scenarios: {
    register: {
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

const url = `${__ENV.BASE}/v1/environments/${__ENV.ENV}/devices`;
const params = { headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${__ENV.KEY}` } };

export default function () {
  const n = exec.scenario.iterationInTest;
  const body = JSON.stringify({
    subscriberExternalId: `reg-${n}`,
    platform: 'PLATFORM_ANDROID',
    provider: 'PROVIDER_FCM',
    token: `reg-${n}-0123456789abcdef0123456789abcdef`,
    installationId: `reg-inst-${n}`,
  });
  const r = http.post(url, body, params);
  if (r.status === 200) accepted.add(1);
  if (r.status >= 500) serverErrors.add(1);
}
