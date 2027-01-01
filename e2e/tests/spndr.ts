import { execFile } from 'node:child_process';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { promisify } from 'node:util';

const exec = promisify(execFile);
const bin = resolve(process.env.SPNDR_E2E_BIN ?? '../bin');

const reply =
  'Hi Dana, thanks for writing. I can see the second charge for invoice INV-2291, and I have asked billing to return it. You will see it in three to five days.';

async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((done) => server.listen(0, '127.0.0.1', done));
  const { port } = server.address() as AddressInfo;
  await new Promise((done) => server.close(done));
  return port;
}

function provider(): Server {
  return createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on('data', (chunk: Buffer) => chunks.push(chunk));
    req.on('end', () => {
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8') || '{}') as {
        stream?: boolean;
        messages?: unknown;
        max_completion_tokens?: number;
        max_tokens?: number;
      };
      const input = Math.ceil(JSON.stringify(body.messages ?? '').length / 4);
      const limit = body.max_completion_tokens ?? body.max_tokens ?? 220;
      const usage = { prompt_tokens: input, completion_tokens: Math.min(220, limit) };
      if (body.stream) {
        res.writeHead(200, { 'content-type': 'text/event-stream' });
        for (const part of reply.split(/(?<= )/)) {
          res.write(`data: ${JSON.stringify({ choices: [{ index: 0, delta: { content: part } }] })}\n\n`);
        }
        res.write(`data: ${JSON.stringify({ choices: [{ index: 0, delta: {}, finish_reason: 'stop' }] })}\n\n`);
        res.write(`data: ${JSON.stringify({ choices: [], usage })}\n\n`);
        res.end('data: [DONE]\n\n');
        return;
      }
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(
        JSON.stringify({
          choices: [{ message: { role: 'assistant', content: reply }, finish_reason: 'stop' }],
          usage,
        }),
      );
    });
  });
}

const node = (id: string, name: string, type: string, x: number, y: number, config: object) => ({
  id,
  name,
  type,
  position: { x, y },
  config,
});

export const replyWorkflow = {
  name: 'Customer reply',
  description: 'Writes a reply to a customer and waits for you to approve it.',
  graph: {
    nodes: [
      node('start', 'New message', 'trigger', 200, 0, { kind: 'webhook' }),
      node('writer', 'Write a reply', 'agent', 200, 120, {
        model: 'openai',
        modelName: 'gpt-4o',
        instructions: 'Write a short and friendly reply.',
        prompt: '{{ $input.text }}',
        maxOutputTokens: 2000,
      }),
      node('review', 'Check the reply', 'approval', 200, 240, {
        message: 'Is this reply good to send?',
      }),
      node('result', 'Reply', 'output', 200, 360, { template: '{{ nodes.writer.output.text }}' }),
    ],
    edges: [
      { id: 'a', source: 'start', target: 'writer' },
      { id: 'b', source: 'writer', target: 'review' },
      { id: 'c', source: 'review', target: 'result', when: 'approved' },
    ],
    state: {},
  },
};

export class Spndr {
  port = 0;
  private home = '';
  private upstream = provider();
  private env: NodeJS.ProcessEnv = {};

  get origin() {
    return `http://127.0.0.1:${this.port}`;
  }

  async start() {
    await new Promise<void>((done) => this.upstream.listen(0, '127.0.0.1', done));
    const { port } = this.upstream.address() as AddressInfo;
    this.home = await mkdtemp(join(tmpdir(), 'spndr-e2e-'));
    this.port = await freePort();
    this.env = {
      ...process.env,
      SPNDR_HOME: this.home,
      SPNDR_KEYSTORE: 'memory',
      SPNDR_UPSTREAM_OPENAI: `http://127.0.0.1:${port}`,
      SPNDR_UPSTREAM_ANTHROPIC: `http://127.0.0.1:${port}`,
    };
    await this.cli('start', '--port', String(this.port));
  }

  async stop() {
    await this.cli('stop').catch(() => undefined);
    await new Promise((done) => this.upstream.close(done));
    await rm(this.home, { recursive: true, force: true });
  }

  async cli(...args: string[]): Promise<string> {
    const { stdout } = await exec(join(bin, 'spndr'), args, { env: this.env });
    return stdout;
  }

  async pairingCode(): Promise<string> {
    const out = JSON.parse(await this.cli('pair', '--json')) as { code: string };
    return out.code;
  }

  async api<T>(method: string, path: string, body?: unknown): Promise<T> {
    const token = (await readFile(join(this.home, 'admin-token'), 'utf8')).trim();
    const response = await fetch(`${this.origin}/api/v1${path}`, {
      method,
      headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
    return JSON.parse(text) as T;
  }

  async addApp(name: string): Promise<string> {
    return (await this.api<{ token: string }>('POST', '/apps', { name })).token;
  }

  chat(token: string, model: string, text: string, maxTokens = 400) {
    return fetch(`${this.origin}/openai/v1/chat/completions`, {
      method: 'POST',
      headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
      body: JSON.stringify({
        model,
        max_completion_tokens: maxTokens,
        messages: [{ role: 'user', content: text }],
      }),
    });
  }
}
