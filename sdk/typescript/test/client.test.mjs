import { test } from 'node:test';
import assert from 'node:assert/strict';
import { inspect } from 'node:util';
import { Client, APIError } from '../dist/index.js';

const binary = process.env.OAISO_SDK_TEST_BINARY;
assert.ok(binary, 'run scripts/verify-local-sdks.py with the Go fixture');
const secret = 'fixture-private-secret-must-never-be-serialized';
const open = () => Client.open({ ProxyAdminSecret: secret }, { binary });

test('lifecycle, exact replay, conflict, binary exec and durable cleanup', async t => {
  const c = await open(); t.after(() => c.close());
  assert.equal(c.capabilities.protocol_version, 1);
  const request = { RequestID: 'typescript/create-1', ProjectDir: '/workspace', Profile: 'compact', NoInternet: true };
  const w = await c.create(request);
  assert.equal((await c.create(request)).ID, w.ID);
  assert.equal((await c.list()).length, 1);
  await assert.rejects(c.create({ ...request, Image: 'different' }), e => e.code === 'conflict' && !e.requiresReconciliation);
  await c.start(w.ID); assert.equal((await c.get(w.ID)).Status, 'running');
  assert.equal((await c.request(request.RequestID)).WorkerID, w.ID);
  assert.ok((await c.profiles())[0].HostMemoryBytes > 0);
  assert.equal((await c.resourcePolicies())[0].pid_limit, 256);
  assert.equal((await c.resourceUsage(w.ID)).Worker, 'fixture');
  assert.equal((await c.proxyCapabilities()).WorkerMTLS, true);
  const result = await c.exec(w.ID, ['echo'], { stdin: Buffer.from([0,255,3]) });
  assert.equal(result.exit_code, 37); assert.deepEqual(result.stdout, Buffer.from([0,255,3]));
  assert.equal(result.stderr.toString(), 'fixture-stderr');
  assert.equal((await c.wait(w.ID)).exit_code, 37);
  await c.stop(w.ID, 0); await c.quarantine(w.ID);
  await c.removeRequest(request.RequestID, true); await c.removeRequest(request.RequestID, true);
  assert.deepEqual(await c.list(), []);
  await assert.rejects(c.create(request), e => e.code === 'request_gone');
});

test('lost response retains worker ID, redacts errors and replays once', async t => {
  const c = await open(); t.after(() => c.close());
  const request = { RequestID: 'lost-result', ProjectDir: '/workspace' };
  await assert.rejects(c.launch(request), e => {
    assert.ok(e instanceof APIError); assert.equal(e.code, 'outcome_unknown'); assert.equal(e.requiresReconciliation, true);
    assert.equal(e.partialResult.ID, 'lost-result');
    assert.ok(!inspect(e).includes(secret)); assert.ok(!JSON.stringify(e).includes(secret)); return true;
  });
  assert.equal((await c.request('lost-result')).State, 'complete');
  assert.equal((await c.launch(request)).ID, 'lost-result');
  assert.equal((await c.list()).length, 1); await c.removeRequest('lost-result', true);
});

test('explicit cancel preserves partial result and wait only cancels wait', async t => {
  const c = await open(); t.after(() => c.close());
  const pending = c.submit('launch', { request: { RequestID: 'block', ProjectDir: '/workspace' } });
  const rejected = assert.rejects(pending.result, e => e.code === 'canceled' && e.requiresReconciliation && (!e.partialResult || e.partialResult.ID === 'partial-worker'));
  assert.equal((await pending.cancel()).accepted, true); await rejected;
  const waiting = c.submit('wait', { worker_id: 'block' });
  const waitRejected = assert.rejects(waiting.result, e => e.code === 'canceled' && !e.requiresReconciliation);
  await waiting.cancel(); await waitRejected; assert.ok((await c.profiles()).length);
});

test('AbortSignal and server deadlines classify uncertain exec outcomes', async t => {
  const c = await open(); t.after(() => c.close());
  const controller = new AbortController();
  const command = c.exec('worker', ['block'], {}, { signal: controller.signal });
  const rejected = assert.rejects(command, e => e.code === 'canceled' && e.requiresReconciliation);
  controller.abort(); await rejected;
  await assert.rejects(c.exec('worker', ['block'], {}, { timeoutMs: 10 }), e => e.code === 'deadline_exceeded' && e.requiresReconciliation);
  await assert.rejects(c.exec('worker', ['overflow']), e => e.codes.includes('output_limit') && e.requiresReconciliation);
  await assert.rejects(c.exec('worker', ['private-error'], {env:['PRIVATE='+secret]}), e => !inspect(e).includes(secret));
});

test('version mismatch fails before use', async () => {
  await assert.rejects(Client.open({ NodeSocket: '/version-mismatch', ProxyAdminSecret: secret }, { binary }), e => e.code === 'version_mismatch' && !inspect(e).includes(secret));
});

test('concurrent calls keep numeric correlation', async t => {
  const c = await open(); t.after(() => c.close());
  const workers = await Promise.all(Array.from({length:8}, (_,i) => c.create({RequestID:`call-${i}`,ProjectDir:'/workspace'})));
  assert.deepEqual(workers.map(w => w.ID), Array.from({length:8},(_,i) => `call-${i}`));
});

test('unsafe/non-finite integers fail before sending a mutation', async t => {
  const c = await open(); t.after(() => c.close());
  for (const timeout_seconds of [NaN, Infinity, 9007199254740992]) {
    assert.throws(() => c.submit('stop', {worker_id:'worker', timeout_seconds}), e => e.code === 'invalid_argument' && !e.requiresReconciliation);
  }
  assert.ok((await c.profiles()).length);
});

test('permission failures are fixed categories and transport loss is uncertain', async t => {
  await assert.rejects(Client.open({NodeSocket:'/permission-denied'}, {binary}), e => e.code === 'permission_denied' && !inspect(e).includes(secret));
  const c = await open(); t.after(() => c.close());
  const command = c.submit('exec',{worker_id:'worker',argv:['block']});
  const failed = assert.rejects(command.result,e => e.code === 'transport_lost' && e.requiresReconciliation);
  c.child.kill('SIGKILL'); await failed;
});

test('absent stdin and explicit empty EOF preserve Go semantics', async t => {
  const c = await open(); t.after(() => c.close());
  assert.equal((await c.exec('worker',['stdin-mode'])).stdout.toString(),'absent');
  assert.equal((await c.exec('worker',['stdin-mode'],{stdin:Buffer.alloc(0)})).stdout.toString(),'empty');
  assert.equal((await c.exec('worker',['stdin-mode'],{stdin:Buffer.from('data')})).stdout.toString(),'present');
});

test('binary files, job offsets, checkpoints and uncertain job start', async t => {
 const c = await open(); t.after(() => c.close());
 const data = Buffer.from([0,255,3]);
 await c.writeFile('worker','binary',data); assert.deepEqual(await c.readFile('worker','binary'),data);
 assert.deepEqual(await c.listFiles('worker'),['binary']);
 const job = await c.startJob('worker',['run']);
 assert.equal((await c.listJobs('worker'))[0].id,job.id);
 assert.equal((await c.jobLogs('worker',job.id,15)).next,22);
 assert.equal((await c.waitJob('worker',job.id)).exit_code,7);
 await c.killJob('worker',job.id);
 await assert.rejects(c.startJob('worker',['lost-job']),e => e.requiresReconciliation && e.partialResult.id === 'job-1');
 const saved = await c.checkpoint('worker');
 assert.equal((await c.inspectCheckpoint(saved.id)).id,saved.id); await c.checkpoints();
 assert.equal((await c.restoreCheckpoint(saved.id,{RequestID:'restore',ProjectDir:'/workspace'})).Image,'checkpoint');
 await c.removeCheckpoint(saved.id);
 assert.throws(() => c.writeFile('worker','binary',Buffer.alloc(512*1024+1)),e => e.code==='invalid_argument');
});

test('terminal control, observation, paste chunks and retained shells', async t => {
  const c = await open(); t.after(() => c.close());
  const worker = await c.launch({RequestID: 'worker', ProjectDir: '/workspace', Terminal: {}});
  const [main] = await c.listSessions(worker.ID);
  const args = [worker.ID, main.session_id];
  const a = await c.attach(...args, 'control');
  await assert.rejects(c.attach(...args, 'control'), e => e.code === 'busy');
  const v = await c.attach(...args, 'observe');
  await assert.rejects(v.writeInput(Buffer.from('x')), e => e.code === 'permission_denied' && !e.requiresReconciliation);
  await assert.rejects(v.resize(40, 10), e => e.code === 'permission_denied' && !e.requiresReconciliation);
  const writes = await Promise.all([a.writeInput(Buffer.alloc(65537, 97)), a.writeInput(Buffer.from('x'))]);
  assert.deepEqual(writes.map(w => w.seq), [2, 3]);
  assert.equal(writes[0].accepted, 65537);
  assert.equal((await v.readFrame(1000)).kind, 'patch');
  assert.equal(v.screen.cursor, (await v.snapshot()).cursor);
  await v.detach();
  assert.equal((await a.resize(20, 6)).rows, 6);
  assert.equal((await a.readFrame()).kind, 'replace');
  const shell = await c.createShellSession(...args, 'review');
  assert.deepEqual(shell, await c.createShellSession(...args, 'review'));
  assert.equal(shell.parent_session_id, main.session_id);
  const child = await c.attach(worker.ID, shell.session_id, 'control');
  assert.equal((await child.writeInput(Buffer.from('確認'))).seq, 1);
  await a.close(); await child.close();
  const again = await c.attach(worker.ID, shell.session_id, 'control');
  assert.ok(again.screen.lines[0].runs[0].text.includes('確認'));
  await c.terminateSession(worker.ID, shell.session_id);
  assert.equal((await again.readFrame()).kind, 'exit');
  assert.equal((await c.getSession(...args)).has_controller, false);
  await assert.rejects(c.terminateSession(...args), e => e.code === 'invalid_argument');
});

test('duplicate and stale input cannot reach a new attachment', async t => {
  const c = await open(); t.after(() => c.close());
  await c.listSessions('worker');
  const owner = await c.attach('worker', 'primary', 'control');
  await owner.writeInput(Buffer.from('first'));
  const stale = {attachment_id: owner.attachmentID, seq: 1, data: 'eA=='};
  await assert.rejects(c.call('write_input', stale), e => e.code === 'invalid_argument');
  await owner.detach();
  const current = await c.attach('worker', 'primary', 'control');
  await assert.rejects(c.call('write_input', {...stale, seq: 2}), e => e.code === 'not_found' && !e.requiresReconciliation);
  await c.detach({attachment_id: owner.attachmentID});
  assert.equal((await current.writeInput(Buffer.from('last'))).seq, 1);
  assert.equal((await current.snapshot()).lines[0].runs[0].text, 'firstlast');
  await current.close();
});

test('attachment abort and uncertain input do not replay bytes', async t => {
  const c = await open(); t.after(() => c.close());
  await c.listSessions('worker');
  const controller = new AbortController();
  const pending = c.attach('worker', 'block', 'control', {signal: controller.signal});
  controller.abort();
  await assert.rejects(pending, e => e.code === 'canceled');
  const a = await c.attach('worker', 'primary', 'control');
  for (const data of ['lost-input', 'other']) {
    await assert.rejects(a.writeInput(Buffer.from(data)), e => e.code === 'outcome_unknown' && e.requiresReconciliation);
  }
  assert.equal((await a.readFrame()).kind, 'idle');
  await a.close();
});
