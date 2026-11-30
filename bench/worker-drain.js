import { sleep } from 'k6';
import http from 'k6/http';
import vote, { baseURL, options as voteOptions, setup as setupVote } from './vote.js';

export const options = {
  ...voteOptions,
  teardownTimeout: '80s',
};

function pendingVotes() {
  const response = http.get(`${baseURL}/metrics`, { tags: { name: 'vote backlog' }, timeout: '3s' });
  const body = typeof response.body === 'string' ? response.body : '';
  const succeeded = /^post_vote_sync_pending_collect_success\s+1\s*$/m.test(body);
  const pending = /^post_vote_sync_pending\s+(\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)\s*$/m.exec(body);
  if (response.status !== 200 || !succeeded || !pending) {
    throw new Error('Unable to read the vote backlog from /metrics');
  }
  return Number(pending[1]);
}

export function setup() {
  const config = setupVote();
  if (pendingVotes() !== 0) {
    throw new Error('The test requires an empty vote queue at startup');
  }
  return config;
}

export default vote;

export function teardown() {
  const startedAt = Date.now();
  let firstSample = null;
  while (Date.now() - startedAt < 60_000) {
    const pending = pendingVotes();
    firstSample = firstSample ?? pending;
    if (pending === 0) {
      console.log(JSON.stringify({
        first_pending_after_load: firstSample,
        drain_observed_ms_after_load: Date.now() - startedAt,
        final_pending: pending,
      }));
      return;
    }
    sleep(0.25);
  }
  throw new Error('The vote backlog was not drained within 60 seconds after load');
}
