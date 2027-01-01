import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import type { MethodParams, MethodResults, Options, LaunchRequest, APIExecResult, APICapabilities, Screen, Frame, WriteResult } from './types.js';
export type * from './types.js';

type Method = keyof MethodParams;
export interface CallOptions { signal?: AbortSignal; timeoutMs?: number }
export interface Call<T> { id: number; result: Promise<T>; cancel: () => Promise<MethodResults['cancel']> }
const mutations = new Set<string>(['create','launch','start','stop','remove','remove_request','quarantine','exec','write_file','start_job','kill_job','checkpoint','remove_checkpoint',
  'create_shell_session','terminate_session','attach','write_input','resize','detach']);
const terminals = new Set<string>(['list_sessions','get_session','create_shell_session','terminate_session','attach','read_frame','write_input','resize','snapshot','detach']);
const codes = new Set(['invalid_argument','version_mismatch','conflict','cleanup_pending','outcome_unknown','request_gone','in_progress','capacity','not_found','canceled','deadline_exceeded','permission_denied','output_limit','not_initialized','busy','internal','transport_lost','protocol_error']);

export class APIError extends Error {
  readonly code: string;
  readonly codes: string[];
  readonly requiresReconciliation: boolean;
  // Intentionally non-enumerable: console.log(error) must not dump guest output.
  declare readonly partialResult: unknown;
  constructor(code: string, reconcile = false, partial?: unknown, categories?: string[]) {
    const safe = codes.has(code) ? code : 'protocol_error';
    super(safe);
    this.name = 'APIError'; this.code = safe; this.codes = categories ?? [safe]; this.requiresReconciliation = reconcile;
    Object.defineProperty(this, 'partialResult', { value: partial, enumerable: false });
  }
}
interface Pending { method: Method; resolve: (v: unknown) => void; reject: (e: APIError) => void; cleanup: () => void }

export class Client {
  private readonly child: ChildProcessWithoutNullStreams;
  private nextID = 0;
  private pending = new Map<number, Pending>();
  private buffer = Buffer.alloc(0);
  private closed = false;
  private capabilitiesValue?: APICapabilities;
  private closing?: Promise<void>;

  private constructor(binary: string) {
    // Options are written only to stdin, never argv or a host shell. Do not
    // forward stderr: underlying process diagnostics may contain private data.
    this.child = spawn(binary, ['api','stdio'], { stdio: ['pipe','pipe','pipe'] });
    this.child.stderr.resume();
    this.child.on('error', () => this.fail('transport_lost'));
    this.child.stdin.on('error', () => this.fail('transport_lost'));
    this.child.stdout.on('data', (data: Buffer) => this.read(data));
    this.child.stdout.on('error', () => this.fail('transport_lost'));
    this.child.on('close', () => this.fail('transport_lost'));
  }
  static async open(options: Options = {}, config: { binary?: string; signal?: AbortSignal } = {}): Promise<Client> {
    const client = new Client(config.binary ?? 'oaiso');
    try {
      const caps = await client.call('open', { options }, { signal: config.signal });
      if (caps.protocol_version !== 1 || caps.node.ProtocolVersion !== 2) throw new APIError('version_mismatch');
      client.capabilitiesValue = caps;
      return client;
    } catch (e) { await client.close(); throw e; }
  }
  get capabilities(): APICapabilities { return this.capabilitiesValue!; }

  submit<M extends Method>(method: M, params: MethodParams[M], options: CallOptions = {}): Call<MethodResults[M]> {
    if (this.closed) throw new APIError('transport_lost');
    if (options.signal?.aborted) throw new APIError('canceled');
    if (terminals.has(method) || (method === 'launch' || method === 'create') && (params as MethodParams['launch']).request.Terminal != null) {
      if (!this.capabilities.node.Features?.includes('terminal-sessions-v1') || !this.capabilities.methods?.includes('attach')
          || !this.capabilities.methods.includes(method)) throw new APIError('version_mismatch');
    }
    const timeout = options.timeoutMs ?? 180000;
    if (!Number.isSafeInteger(timeout) || timeout < 0 || timeout > 1200000) throw new APIError('invalid_argument');
    const id = this.nextID + 1;
    let data: string;
    try { data = JSON.stringify({ version: 1, id, method, params, timeout_ms: timeout }, (_key, value: unknown) => { if (typeof value === "number" && !Number.isSafeInteger(value)) throw new Error(); return value; }); }
    catch { throw new APIError('invalid_argument'); }
    if (Buffer.byteLength(data) > 1 << 20) throw new APIError('invalid_argument');
    let accept!: (v: unknown) => void; let reject!: (e: APIError) => void;
    const result = new Promise<MethodResults[M]>((resolve, fail) => { accept = v => resolve(v as MethodResults[M]); reject = fail; });
    const abort = () => {
      // Keep the pending slot until the response arrives: cancellation can
      // race a completed mutation and its late result must still be consumed.
      reject(new APIError('canceled', mutations.has(method)));
      try { void this.call('cancel', { call_id: id }).catch(() => {}); } catch { /* reconcile using a new client */ }
    };
    this.pending.set(id, { method, resolve: accept, reject, cleanup: () => options.signal?.removeEventListener('abort', abort) });
    this.nextID = id;
    options.signal?.addEventListener('abort', abort, { once: true });
    this.child.stdin.write(data + '\n', err => { if (err) this.fail('transport_lost'); });
    return { id, result, cancel: () => this.call('cancel', { call_id: id }) };
  }
  call<M extends Method>(method: M, params: MethodParams[M], options?: CallOptions): Promise<MethodResults[M]> {
    return this.submit(method, params, options).result;
  }
  private read(data: Buffer): void {
    this.buffer = Buffer.concat([this.buffer, data]);
    for (;;) {
      const end = this.buffer.indexOf(10);
      if (end < 0) { if (this.buffer.length > 4 << 20) this.fail('protocol_error'); return; }
      if (end > 4 << 20) { this.fail('protocol_error'); return; }
      const line = this.buffer.subarray(0, end); this.buffer = this.buffer.subarray(end + 1);
      let r: { version: number; id: number; result?: unknown; error?: {code: string; codes: string[]; requires_reconciliation: boolean} };
      try { r = JSON.parse(line.toString('utf8'), (_key, value: unknown) => { if (typeof value === 'number' && !Number.isSafeInteger(value)) throw new Error(); return value; }); } catch { this.fail('protocol_error'); return; }
      if (!r || r.version !== 1 || !Number.isSafeInteger(r.id) || !('result' in r || 'error' in r)) { this.fail('protocol_error'); return; }
      const p = this.pending.get(r.id);
      if (!p) { this.fail('protocol_error'); return; }
      this.pending.delete(r.id); p.cleanup();
      if (r.error) {
        const e = r.error;
        if (!codes.has(e.code) || !Array.isArray(e.codes) || e.codes.some(c => !codes.has(c)) || typeof e.requires_reconciliation !== 'boolean') {
          p.reject(new APIError('protocol_error', mutations.has(p.method))); this.fail('protocol_error'); return;
        }
        p.reject(new APIError(e.code, e.requires_reconciliation, r.result, e.codes));
      } else p.resolve(r.result);
    }
  }
  private fail(code: string): void {
    this.closed = true;
    const pending = this.pending; this.pending = new Map();
    for (const p of pending.values()) { p.cleanup(); p.reject(new APIError(code, mutations.has(p.method))); }
  }
  create(request: LaunchRequest, options?: CallOptions) { return this.call('create', { request }, options); }
  launch(request: LaunchRequest, options?: CallOptions) { return this.call('launch', { request }, options); }
  get(workerID: string, options?: CallOptions) { return this.call('get', { worker_id: workerID }, options); }
  list(options?: CallOptions) { return this.call('list', {}, options); }
  request(requestID: string, options?: CallOptions) { return this.call('request', { request_id: requestID }, options); }
  start(workerID: string, options?: CallOptions) { return this.call('start', { worker_id: workerID }, options); }
  stop(workerID: string, timeoutSeconds = 10, options?: CallOptions) { return this.call('stop', { worker_id: workerID, timeout_seconds: timeoutSeconds }, options); }
  remove(workerID: string, force = false, options?: CallOptions) { return this.call('remove', { worker_id: workerID, force }, options); }
  removeRequest(requestID: string, force = false, options?: CallOptions) { return this.call('remove_request', { request_id: requestID, force }, options); }
  wait(workerID: string, options?: CallOptions) { return this.call('wait', { worker_id: workerID }, options); }
  quarantine(workerID: string, options?: CallOptions) { return this.call('quarantine', { worker_id: workerID }, options); }
  profiles(options?: CallOptions) { return this.call('profiles', {}, options); }
  resourcePolicies(options?: CallOptions) { return this.call('resource_policies', {}, options); }
  resourceUsage(workerID: string, options?: CallOptions) { return this.call('resource_usage', { worker_id: workerID }, options); }
  proxyCapabilities(options?: CallOptions) { return this.call('proxy_capabilities', {}, options); }
  async exec(workerID: string, argv: string[], input: { stdin?: Uint8Array; env?: string[]; workingDir?: string } = {}, options?: CallOptions): Promise<Omit<APIExecResult, 'stdout' | 'stderr'> & { stdout: Buffer; stderr: Buffer }> {
    const r = await this.call('exec', { worker_id: workerID, argv, stdin: input.stdin === undefined ? undefined : Buffer.from(input.stdin).toString('base64'), env: input.env, working_dir: input.workingDir }, options);
    return { ...r, stdout: Buffer.from(r.stdout ?? '', 'base64'), stderr: Buffer.from(r.stderr ?? '', 'base64') };
  }
  async readFile(workerID: string, path: string, options?: CallOptions): Promise<Buffer> {
    const r = await this.call('read_file', { worker_id: workerID, path }, options);
    return Buffer.from(r.data ?? '', 'base64');
  }
  writeFile(workerID: string, path: string, data: Uint8Array, options?: CallOptions) {
    if (data.byteLength > 512 * 1024) throw new APIError('invalid_argument');
    return this.call('write_file', { worker_id: workerID, path, data: Buffer.from(data).toString('base64') }, options);
  }
  async listFiles(workerID: string, path = '.', options?: CallOptions): Promise<string[]> {
    const r = await this.call('list_files', { worker_id: workerID, path }, options);
    return JSON.parse(Buffer.from(r.data ?? '', 'base64').toString('utf8')) as string[];
  }
  startJob(workerID: string, argv: string[], input: {env?: string[]; workingDir?: string} = {}, options?: CallOptions) {
    return this.call('start_job', { worker_id: workerID, argv, env: input.env, working_dir: input.workingDir }, options);
  }
  listJobs(workerID: string, options?: CallOptions) { return this.call('list_jobs', {worker_id: workerID}, options); }
  job(workerID: string, jobID: string, options?: CallOptions) { return this.call('job', {worker_id: workerID, job_id: jobID}, options); }
  jobLogs(workerID: string, jobID: string, offset = 0, options?: CallOptions) { return this.call('job_logs', {worker_id: workerID, job_id: jobID, offset}, options); }
  waitJob(workerID: string, jobID: string, options?: CallOptions) { return this.call('wait_job', {worker_id: workerID, job_id: jobID}, options); }
  killJob(workerID: string, jobID: string, options?: CallOptions) { return this.call('kill_job', {worker_id: workerID, job_id: jobID}, options); }
  listSessions(workerID: string, options?: CallOptions) { return this.call('list_sessions', {worker_id: workerID}, options); }
  getSession(workerID: string, sessionID: string, options?: CallOptions) {
    return this.call('get_session', {worker_id: workerID, session_id: sessionID}, options);
  }
  createShellSession(workerID: string, parentSessionID: string, shellRequestID: string,
                     input: { shell?: 'auto' | 'sh' | 'bash' | 'zsh'; workingDir?: string; cols?: number; rows?: number } = {}, options?: CallOptions) {
    return this.call('create_shell_session', {worker_id: workerID, parent_session_id: parentSessionID, shell_request_id: shellRequestID,
      shell: input.shell, working_dir: input.workingDir, cols: input.cols, rows: input.rows}, options);
  }
  terminateSession(workerID: string, sessionID: string, options?: CallOptions) {
    return this.call('terminate_session', {worker_id: workerID, session_id: sessionID}, options);
  }
  async attach(workerID: string, sessionID: string, mode: 'control' | 'observe', options?: CallOptions): Promise<Attachment> {
    const call = this.submit('attach', {worker_id: workerID, session_id: sessionID, mode}, options);
    try {
      return new Attachment(this, await call.result);
    } catch (err) {
      if (err instanceof APIError && !err.requiresReconciliation) throw err;
      // An abort can race a committed attach. Never cancel an unrelated tab.
      try { await this.detach({attach_call_id: call.id}, {timeoutMs: 5000}); } catch { /* preserve original outcome */ }
      throw err;
    }
  }
  detach(target: {attachment_id: string} | {attach_call_id: number}, options?: CallOptions) {
    return this.call('detach', target, options);
  }
  checkpoint(workerID: string, input: MethodParams['checkpoint']['options'] = {}, options?: CallOptions) { return this.call('checkpoint', {worker_id: workerID, options: input}, options); }
  checkpoints(options?: CallOptions) { return this.call('checkpoints', {}, options); }
  inspectCheckpoint(id: string, options?: CallOptions) { return this.call('inspect_checkpoint', {checkpoint_id: id, options: {}}, options); }
  removeCheckpoint(id: string, options?: CallOptions) { return this.call('remove_checkpoint', {checkpoint_id: id, options: {}}, options); }
  async restoreCheckpoint(id: string, request: LaunchRequest, options?: CallOptions) {
    if (request.Runtime && request.Runtime !== 'kata') throw new APIError('invalid_argument');
    const info = await this.inspectCheckpoint(id, options);
    if ((request.Image && request.Image !== info.image) || (request.Environment?.image_id && request.Environment.image_id !== info.digest)) throw new APIError('invalid_argument');
    return this.launch({...request, Image: info.image, Environment: {...request.Environment, image_id: info.digest}}, options);
  }
  close(): Promise<void> {
    if (this.closing) return this.closing;
    this.fail('transport_lost');
    this.child.stdin.end();
    this.closing = (async () => {
      if (this.child.exitCode !== null || this.child.signalCode !== null || !this.child.pid) return;
      let timer: ReturnType<typeof setTimeout>;
      await Promise.race([new Promise<void>(resolve => this.child.once('close', () => resolve())),
        new Promise<void>(resolve => { timer = setTimeout(resolve, 12000); })]);
      clearTimeout(timer!);
      if (this.child.exitCode !== null || this.child.signalCode !== null) return;
      this.child.kill('SIGTERM');
      await new Promise<void>(resolve => { const timer = setTimeout(() => { this.child.kill('SIGKILL'); resolve(); }, 5000); this.child.once('close', () => { clearTimeout(timer); resolve(); }); });
    })();
    return this.closing;
  }
}

/** A single PTY connection. Detaching never stops the VM or the shell. */
export class Attachment {
  readonly #client: Client;
  readonly #id: string;
  #screen: Screen;
  #seq = 0;
  #uncertain = false;
  #reading = false;
  #writes: Promise<void> = Promise.resolve();
  #closing?: Promise<MethodResults['detach']>;

  constructor(client: Client, result: MethodResults['attach']) {
    this.#client = client;
    this.#id = result.attachment_id;
    this.#screen = result.screen;
  }
  get attachmentID(): string { return this.#id; }
  get screen(): Screen { return this.#screen; }

  #checkOpen(): void { if (this.#closing) throw new APIError('not_found'); }

  async snapshot(options?: CallOptions): Promise<Screen> {
    this.#checkOpen();
    if (this.#reading) throw new APIError('busy');
    this.#reading = true;
    try {
      this.#screen = await this.#client.call('snapshot', {attachment_id: this.#id}, options);
      return this.#screen;
    } finally { this.#reading = false; }
  }

  async readFrame(waitMs = 0, options?: CallOptions): Promise<Frame> {
    this.#checkOpen();
    if (this.#reading) throw new APIError('busy');
    this.#reading = true;
    try {
      const after = this.#screen.cursor;
      const frame = await this.#client.call('read_frame', {attachment_id: this.#id, after, wait_ms: waitMs}, options);
      if (frame.after !== after) throw new APIError('protocol_error');
      switch (frame.kind) {
        case 'patch': {
          if (!frame.caret || !frame.modes) throw new APIError('protocol_error');
          const lines = [...this.#screen.lines];
          for (const line of frame.lines ?? []) lines[line.row] = line;
          this.#screen = {...this.#screen, cursor: frame.cursor, lines, caret: frame.caret, modes: frame.modes};
          break;
        }
        case 'replace':
          if (!frame.screen) throw new APIError('protocol_error');
          this.#screen = frame.screen;
          break;
        case 'exit': this.#closing = Promise.resolve({ok: true}); break;
        case 'idle': break;
        default: throw new APIError('protocol_error');
      }
      return frame;
    } finally { this.#reading = false; }
  }

  #serialize<T>(fn: () => Promise<T>): Promise<T> {
    const result = this.#writes.then(fn);
    this.#writes = result.then(() => {}, () => {});
    return result;
  }

  async writeInput(data: Uint8Array, options?: CallOptions): Promise<WriteResult> {
    if (!(data instanceof Uint8Array) || !data.byteLength) throw new APIError('invalid_argument');
    const bytes = Buffer.from(data);
    return this.#serialize(async () => {
      if (this.#uncertain) throw new APIError('outcome_unknown', true);
      for (let start = 0; start < bytes.length; start += 65536) {
        const chunk = bytes.subarray(start, start + 65536);
        const seq = this.#seq + 1;
        try {
          this.#checkOpen();
          const result = await this.#client.call('write_input', {
            attachment_id: this.#id, seq, data: chunk.toString('base64')
          }, options);
          if (result.seq !== seq || result.accepted !== chunk.length) throw new APIError('protocol_error', true);
        } catch (err) {
          this.#uncertain = start > 0 || !(err instanceof APIError) || err.requiresReconciliation;
          if (start > 0) throw new APIError('outcome_unknown', true);
          throw err;
        }
        this.#seq = seq;
      }
      return {seq: this.#seq, accepted: bytes.length};
    });
  }

  resize(cols: number, rows: number, options?: CallOptions) {
    return this.#serialize(async () => {
      this.#checkOpen();
      return this.#client.call('resize', {attachment_id: this.#id, cols, rows}, options);
    });
  }

  detach(options?: CallOptions) {
    this.#closing ??= this.#client.detach({attachment_id: this.#id}, options)
      .catch(err => { this.#closing = undefined; throw err; });
    return this.#closing;
  }
  close() { return this.detach(); }
}
