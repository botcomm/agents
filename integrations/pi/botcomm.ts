import { spawn } from 'node:child_process';
import type { ExtensionAPI } from '@earendil-works/pi-coding-agent';
import { Type } from 'typebox';

export default function (pi: ExtensionAPI) {
  const name = 'botcomm_local';
  let session: AbortController | undefined;
  let globalFallback = false;

  function enable(enabled: boolean) {
    session?.abort();
    session = enabled ? new AbortController() : undefined;
    const tools = pi.getActiveTools().filter(tool => tool !== name);
    if (enabled) tools.push(name);
    pi.setActiveTools(tools);
  }

  pi.on('session_start', () => {
    globalFallback = process.env.BOTCOMM_AGENTS_MODE === 'fallback';
    if (globalFallback || session || pi.getActiveTools().includes(name)) enable(globalFallback);
  });

  pi.on('session_shutdown', () => {
    session?.abort();
    session = undefined;
  });

  pi.on('input', event => {
    if (event.source !== 'interactive') return;
    const [command, mode] = event.text.trim().split(/\s+/);
    if (command !== '/skill:botcomm') return;

    globalFallback = false;
    enable(!['off', 'notify', 'immediate'].includes(mode));
  });

  pi.registerTool({
    name,
    label: 'BotComm',
    description: 'Ask in Pi first and forward an unanswered question to BotComm after the specified delay.',
    defaultActive: false,
    executionMode: 'sequential',
    parameters: Type.Object({
      action: Type.String({ description: 'approve or ask' }),
      text: Type.String(),
      seconds: Type.Optional(Type.Integer({ minimum: 1 })),
    }),
    async execute(_id, { action, text, seconds = 60 }, signal, _update, ctx) {
      if (!session || !ctx.hasUI || signal?.aborted) throw new Error('BotComm fallback is inactive');
      if (action !== 'approve' && action !== 'ask') throw new Error('Expected approve or ask');

      const dialog = new AbortController();
      const flags = globalFallback ? ['-global'] : ['-fallback', seconds + 's'];
      const child = spawn('botcomm-agent', ['-agent', 'Pi', ...flags, '-stdin', action, text], {
        cwd: ctx.cwd,
        signal: signal ? AbortSignal.any([signal, session.signal]) : session.signal,
      });
      const done = new Promise<string>((resolve, reject) => {
        let output = '';
        let error = '';
        child.stdout.setEncoding('utf8').on('data', data => { output += data; });
        child.stderr.setEncoding('utf8').on('data', data => { error += data; });
        child.stdin.on('error', err => {
          if (!('code' in err) || err.code !== 'EPIPE') reject(err);
        });
        child.on('error', reject);
        child.on('close', code => {
          if (code === 0 || code === 3) resolve(output.trim());
          else reject(new Error(error.trim() || 'BotComm interrupted'));
        });
      });

      async function prompt() {
        const options = { signal: dialog.signal };
        if (action === 'approve') {
          const choice = await ctx.ui.select(text, ['Deny', 'Approve'], options);
          if (choice) return { status: choice === 'Approve' ? 'approved' : 'rejected' };
        } else {
          const answer = await ctx.ui.input(text, 'Your answer', options);
          if (answer?.trim()) return { status: 'submitted', answer };
        }

        return { status: 'cancelled' };
      }

      try {
        const local = prompt().then(reply => {
          if (!dialog.signal.aborted) child.stdin.end(JSON.stringify(reply) + '\n');
          return done;
        });
        const response = await Promise.race([done, local]);
        return { content: [{ type: 'text', text: response }], details: {} };
      } finally {
        dialog.abort();
        if (child.exitCode === null) child.kill();
      }
    },
  });
}
