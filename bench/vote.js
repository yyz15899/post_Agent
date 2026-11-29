import { check } from 'k6';
import exec from 'k6/execution';
import http from 'k6/http';

export const baseURL = (__ENV.BASE_URL || 'http://127.0.0.1:8081').replace(/\/$/, '');
const postID = __ENV.POST_ID;

function positiveInteger(name, fallback) {
  const value = Number(__ENV[name] || fallback);
  if (!Number.isSafeInteger(value) || value < 1) {
    throw new Error(name + ' must be a positive integer');
  }
  return value;
}

const startRps = positiveInteger('START_RPS', 20);
const targetRps = positiveInteger('TARGET_RPS', 140);
const rampSeconds = positiveInteger('RAMP_SECONDS', 10);
const holdSeconds = positiveInteger('HOLD_SECONDS', 10);
const maxVUs = positiveInteger('MAX_VUS', 100);

export const options = {
  scenarios: {
    vote: {
      executor: 'ramping-arrival-rate',
      startRate: startRps,
      timeUnit: '1s',
      preAllocatedVUs: Math.min(targetRps, maxVUs),
      maxVUs,
      gracefulStop: '6s',
      stages: [
        { duration: rampSeconds + 's', target: targetRps },
        { duration: holdSeconds + 's', target: targetRps },
      ],
    },
  },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    checks: ['rate==1'],
    dropped_iterations: ['count==0'],
    'http_req_failed{operation:vote}': [
      { threshold: 'rate<0.01', abortOnFail: true, delayAbortEval: '10s' },
    ],
    'http_req_duration{operation:vote}': [
      { threshold: 'p(95)<500', abortOnFail: true, delayAbortEval: '10s' },
    ],
  },
};

export function setup() {
  const tokens = __ENV.VOTE_TOKENS ? JSON.parse(__ENV.VOTE_TOKENS) : [__ENV.VOTE_TOKEN];
  if (
    !Array.isArray(tokens) || !tokens.length ||
    tokens.some((token) => typeof token !== 'string' || !token.trim()) ||
    !/^[1-9][0-9]*$/.test(postID || '')
  ) {
    throw new Error('Set a positive POST_ID and VOTE_TOKEN or a nonempty VOTE_TOKENS JSON array');
  }

  const direction = Number(__ENV.VOTE_DIRECTION || 1);
  if (direction !== 1 && direction !== -1) {
    throw new Error('VOTE_DIRECTION must be 1 or -1');
  }
  return { tokens, direction };
}

export default function vote({ tokens, direction }) {
  // 同一帖子下轮流使用不同账号，分别复现多账号并发和单账号热点。
  const token = tokens[exec.scenario.iterationInTest % tokens.length];
  const response = http.post(
    baseURL + '/api/posts/' + postID + '/vote',
    JSON.stringify({ direction }),
    {
      headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token },
      tags: { name: '/api/posts/:id/vote', operation: 'vote' },
      timeout: '5s',
      redirects: 0,
    },
  );
  check(response, { 'vote HTTP 200': (result) => result.status === 200 });
}
