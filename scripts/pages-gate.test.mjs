import assert from 'node:assert/strict';
import { test } from 'node:test';
import { decidePagesDeploy } from './pages-gate.mjs';

test('skips the deploy when Pages is not enabled', () => {
  const decision = decidePagesDeploy(404, { message: 'Not Found' });
  assert.equal(decision.deploy, false);
  assert.equal(decision.fail, false);
  assert.match(decision.message, /not enabled/i);
});

test('deploys when the site uses the GitHub Actions source', () => {
  assert.deepEqual(decidePagesDeploy(200, { build_type: 'workflow' }), {
    deploy: true,
    fail: false,
    message: '',
  });
});

test('fails when Pages is on but the source is not GitHub Actions', () => {
  const decision = decidePagesDeploy(200, { build_type: 'legacy' });
  assert.equal(decision.fail, true);
  assert.match(decision.message, /legacy/);
});

test('fails on any other Pages API status', () => {
  const decision = decidePagesDeploy(403, { message: 'Resource not accessible by integration' });
  assert.equal(decision.fail, true);
  assert.match(decision.message, /HTTP 403/);
});
