import type { Answer, CreateTaskInput, QAMessage, Segment, Task } from '@video-notes/shared';

export type AcquisitionStatus = {
  ytDlpAvailable: boolean;
  ffmpegAvailable: boolean;
  asrConfigured: boolean;
};

export type RetrievalStatus = {
  embeddingConfigured: boolean;
  rerankConfigured: boolean;
  chunkerVersion: string;
  backend?: string;
  database?: string;
};

export type Health = {
  ok: boolean;
  aiEnabled: boolean;
  acquisition: AcquisitionStatus;
  retrieval?: RetrievalStatus;
};

const host = typeof window === 'undefined' ? 'localhost' : window.location.hostname;
const protocol = typeof window !== 'undefined' && window.location.protocol === 'https:' ? 'https:' : 'http:';
const port = import.meta.env.VITE_API_PORT || '8790';

export const defaultApiUrl = import.meta.env.VITE_API_URL || `${protocol}//${host}:${port}`;

export function makeApi(base: string) {
  async function request<T>(path: string, body?: unknown): Promise<T> {
    let response: Response;
    try {
      response = await fetch(`${base.replace(/\/$/, '')}${path}`, {
        method: body === undefined ? 'GET' : 'POST',
        headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
        body: body === undefined ? undefined : JSON.stringify(body),
        signal: AbortSignal.timeout(path.endsWith('/questions') ? 75000 : 15000),
      });
    } catch {
      throw new Error('无法连接服务。请确认后端已启动，并在设置中检查服务地址。');
    }
    const result = await response.json().catch(() => null);
    if (!response.ok) {
      const message = result && typeof result.message === 'string' ? result.message : '请求失败，请重试';
      throw new Error(message);
    }
    return result as T;
  }
  async function askStream(id: string, question: string, handlers: { onDelta: (text: string) => void; onAnswer: (answer: Answer) => void }): Promise<Answer> {
    let response: Response;
    try {
      response = await fetch(`${base.replace(/\/$/, '')}/tasks/${id}/questions/stream`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ question }),
        signal: AbortSignal.timeout(300000),
      });
    } catch {
      throw new Error('无法连接流式问答服务。请确认后端已重启并支持流式接口。');
    }
    if (!response.ok || !response.body) {
      const result = await response.json().catch(() => null);
      throw new Error(result && typeof result.message === 'string' ? result.message : '流式问答请求失败，请重试');
    }
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    let answer: Answer | null = null;
    let streamError = '';
    const handleBlock = (block: string) => {
      let event = 'message';
      const data: string[] = [];
      for (const line of block.split('\n')) {
        if (line.startsWith('event:')) event = line.slice(6).trim();
        else if (line.startsWith('data:')) data.push(line.slice(5).trim());
      }
      if (!data.length) return;
      let value: unknown;
      try {
        value = JSON.parse(data.join('\n'));
      } catch {
        return;
      }
      if (event === 'delta' && value && typeof (value as { text?: unknown }).text === 'string') {
        handlers.onDelta((value as { text: string }).text);
      } else if (event === 'done') {
        answer = value as Answer;
        handlers.onAnswer(answer);
      } else if (event === 'error' && value && typeof (value as { message?: unknown }).message === 'string') {
        streamError = (value as { message: string }).message;
      }
    };
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');
      let boundary = buffer.indexOf('\n\n');
      while (boundary >= 0) {
        handleBlock(buffer.slice(0, boundary));
        buffer = buffer.slice(boundary + 2);
        boundary = buffer.indexOf('\n\n');
      }
    }
    buffer += decoder.decode();
    if (buffer.trim()) handleBlock(buffer.trim());
    if (streamError) throw new Error(streamError);
    if (!answer) throw new Error('流式回答未正常结束，请重试');
    return answer;
  }

  return {
    health: () => request<Health>('/health'),
    eventsUrl: (id: string) => `${base.replace(/\/$/, '')}/tasks/${id}/events`,
    list: () => request<Task[]>('/tasks'),
    get: (id: string) => request<Task>(`/tasks/${id}`),
    create: (input: CreateTaskInput) => request<Task>('/tasks', input),
    attach: (id: string, transcript: string) => request<Task>(`/tasks/${id}/transcript`, { transcript }),
    retry: (id: string) => request<Task>(`/tasks/${id}/retry`, {}),
    transcript: (id: string) => request<Segment[]>(`/tasks/${id}/transcript`),
    ask: (id: string, question: string) => request<Answer>(`/tasks/${id}/questions`, { question }),
    askStream,
    messages: (id: string) => request<QAMessage[]>(`/tasks/${id}/messages`),
    resummarize: (id: string) => request<Task>(`/tasks/${id}/resummarize`, {}),
  };
}
