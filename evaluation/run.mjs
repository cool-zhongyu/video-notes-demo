import { readFile, writeFile } from 'node:fs/promises';
import { performance } from 'node:perf_hooks';
import { setTimeout as delay } from 'node:timers/promises';

const base = (process.argv[2] ?? 'http://127.0.0.1:8790').replace(/\/$/, '');
const cases = JSON.parse(await readFile(new URL('./cases.json', import.meta.url), 'utf8'));
const results = [];

async function request(path, body) {
  const response = await fetch(base + path, {
    method: body === undefined ? 'GET' : 'POST',
    headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(180_000),
  });
  if (!response.ok) throw new Error(`${path} HTTP ${response.status}`);
  return response.json();
}

async function complete(task) {
  const deadline = performance.now() + 300_000;
  while (['queued', 'processing'].includes(task.status) && performance.now() < deadline) {
    await delay(250);
    task = await request(`/tasks/${task.id}`);
  }
  if (task.status !== 'completed') throw new Error(`${task.status}: ${task.message}`);
  return task;
}

const health = await request('/health');
for (const item of cases) {
  try {
    const started = performance.now();
    const task = await complete(await request('/tasks', {
      source: 'manual', title: `产品评测 ${item.id}`, transcript: item.transcript,
    }));
    const durationMs = Math.round(performance.now() - started);
    const segments = await request(`/tasks/${task.id}/transcript`);
    const byId = new Map(segments.map(segment => [segment.id, segment]));
    const summary = task.summary;
    results.push({
      id: item.id, taskId: task.id, durationMs, summary, gold: item.summaryGold,
      checks: {
        source: task.transcriptSource === 'manual',
        timestamps: segments.length === item.timestamps.length &&
          segments.every((segment, index) => segment.start === item.timestamps[index]) &&
          task.hasTimestamps === item.timestamps.some(value => value !== null),
        mode: summary.mode === (health.aiEnabled ? 'ai' : 'extractive'),
        summaryReferences: summary.highlights.length > 0 && [...summary.highlights, ...summary.chapters]
          .every(entry => entry.evidenceIds.length > 0 && entry.evidenceIds.every(id => byId.has(id))),
      },
    });
    for (const question of item.questions) {
      if (question.aiOnly && summary.mode !== 'ai') {
        results.push({ id: question.id, status: 'skipped', reason: '需要 AI 总结模式' });
        continue;
      }
      try {
        const asked = performance.now();
        const answer = await request(`/tasks/${task.id}/questions`, { question: question.question });
        const elapsed = Math.round(performance.now() - asked);
        const checks = question.evidence.length === 0
          ? { insufficient: answer.mode === 'insufficient' && answer.evidenceIds.length === 0 }
          : {
              evidenceCoverage: answer.mode !== 'insufficient' && question.evidence.every(
                index => answer.evidenceIds.includes(segments[index - 1]?.id),
              ),
              validReferences: answer.evidenceIds.every(id => byId.has(id)),
              exactQuotes: answer.mode !== 'ai' || Boolean(answer.citations?.length) &&
                answer.citations.every(citation => citation.verified && citation.quote?.trim() &&
                  byId.get(citation.segmentId)?.text.includes(citation.quote) &&
                  answer.evidenceIds.includes(citation.segmentId)),
            };
        results.push({ ...question, durationMs: elapsed, answer, checks });
      } catch (error) {
        results.push({ id: question.id, error: error.message });
      }
    }
  } catch (error) {
    results.push({ id: item.id, error: error.message });
  }
}
for (const result of results) {
  result.status ??= result.error ? 'error' : Object.values(result.checks).every(Boolean) ? 'pass' : 'fail';
  console.log(result.id, result.status, result.checks ?? result.error ?? result.reason);
}
const report = { createdAt: new Date().toISOString(), health, results };
if (process.argv[3]) await writeFile(process.argv[3], JSON.stringify(report, null, 2) + '\n');
if (results.some(result => ['fail', 'error'].includes(result.status))) process.exitCode = 1;
