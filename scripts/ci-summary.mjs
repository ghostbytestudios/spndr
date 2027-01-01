import fs from 'node:fs';

const names = {
  lint: 'Lint, format, and typecheck',
  web: 'Web tests and build',
  app: 'App tests on Linux, macOS, and Windows',
  engine: 'Engine tests on Linux, macOS, and Windows',
  'spend-cap': 'Spend-cap enforcement and usage log',
  'end-to-end': 'End to end on Linux and macOS',
  browser: 'Browser tests and pictures',
};
const results = JSON.parse(process.env.RESULTS || '{}');

const lines = ['## Spndr CI', '', '| Check | Result |', '| --- | --- |'];
let failed = false;
for (const [id, name] of Object.entries(names)) {
  const status = results[id]?.result ?? 'missing';
  const pass = status === 'success';
  if (!pass) failed = true;
  lines.push(`| ${name} | ${pass ? 'pass' : 'fail'} (${status}) |`);
}
lines.push('');
lines.push(
  failed
    ? 'One or more checks failed. Open the failed job. Its error annotation names the local command that reproduces it.'
    : 'All checks passed.',
);
const summary = `${lines.join('\n')}\n`;
if (process.env.GITHUB_STEP_SUMMARY) fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, summary);
console.log(summary);
if (failed) {
  console.log(
    '::error title=Spndr CI::One or more checks failed. Open the failed job for the local command that reproduces it.',
  );
  process.exit(1);
}
