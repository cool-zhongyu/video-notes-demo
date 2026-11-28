import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import type { Answer, Segment, Task } from '@video-notes/shared';
import { defaultApiUrl, makeApi, type AcquisitionStatus, type RetrievalStatus } from './api';

const statusText: Record<Task['status'], string> = {
  awaiting_transcript: '等待字幕',
  queued: '排队中',
  processing: '整理中',
  completed: '已完成',
  failed: '处理失败',
};
const platformText: Record<Task['platform'], string> = { youtube: 'YouTube', bilibili: 'Bilibili', import: '字幕导入', sample: '内置样例' };
const transcriptSourceText = { platform: '视频自带字幕', asr: '音轨转写', manual: '手动导入', sample: '内置样例' };

function transcriptDetails(task: Task) {
  const source = task.transcriptSource ? transcriptSourceText[task.transcriptSource] : platformText[task.platform];
  const time = !task.hasTimestamps ? '未提供时间戳' : task.timestampSource === 'asr' ? '含语音识别时间戳' : '保留字幕时间戳';
  return `${source}${task.subtitleLanguage ? `（${task.subtitleLanguage}）` : ''} · ${time}`;
}

function clock(seconds: number | null) {
  if (seconds === null) return '未提供时间';
  const value = Math.floor(seconds);
  return value >= 3600
    ? `${Math.floor(value / 3600)}:${String(Math.floor(value / 60) % 60).padStart(2, '0')}:${String(value % 60).padStart(2, '0')}`
    : `${String(Math.floor(value / 60)).padStart(2, '0')}:${String(value % 60).padStart(2, '0')}`;
}

function formatDate(value?: string) {
  if (!value) return '';
  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime())) return value;
  return parsed.toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function formatDuration(milliseconds: number) {
  return milliseconds < 1000 ? `${milliseconds} 毫秒` : `${(milliseconds / 1000).toFixed(1)} 秒`;
}

function formatTime(value?: string) {
  if (!value) return '';
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? '' : parsed.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
}

function TimestampLink({ start, task }: { start: number | null; task: Task }) {
  if (start === null) return null;
  let href: string | null = null;
  if (task.url && start !== null) {
    try {
      const url = new URL(task.url);
      if (task.platform === 'youtube') url.searchParams.set('t', `${Math.floor(start)}s`);
      else url.searchParams.set('t', `${Math.floor(start)}`);
      href = url.toString();
    } catch {
      href = null;
    }
  }
  if (!href) return <span className="timestamp-chip muted">{clock(start)}</span>;
  return <a className="timestamp-chip" href={href} target="_blank" rel="noreferrer">{clock(start)}</a>;
}

function Button({ label, onClick, variant = 'primary', disabled = false }: { label: string; onClick: () => void; variant?: 'primary' | 'secondary' | 'ghost'; disabled?: boolean }) {
  return <button type="button" className={`btn btn-${variant}`} disabled={disabled} onClick={onClick}>{label}</button>;
}

function Spinner() {
  return <span className="spinner" aria-label="处理中" />;
}

function Sidebar({ history, activeId, onNew, onSelect, connected, onSettings }: {
  history: Task[];
  activeId?: string;
  onNew: () => void;
  onSelect: (task: Task) => void;
  connected: boolean | null;
  onSettings: () => void;
}) {
  return <aside className="sidebar">
    <div className="sidebar-top">
      <div className="brand"><span className="brand-mark">片</span><span className="brand-name">片刻笔记</span></div>
      <button type="button" className="new-note" onClick={onNew}><span>＋</span> 新建笔记</button>
    </div>
    <div className="history-block">
      <p className="sidebar-label">最近笔记</p>
      <div className="history-list">
        {!history.length ? <p className="sidebar-empty">还没有笔记</p> : history.map(item => <button
          type="button"
          key={item.id}
          className={`history-item ${activeId === item.id ? 'active' : ''}`}
          onClick={() => onSelect(item)}
        >
          <span className="history-title">{item.title}</span>
          <span className="history-meta"><span>{platformText[item.platform]}</span><span>{statusText[item.status]}</span></span>
        </button>)}
      </div>
    </div>
    <div className="sidebar-footer">
      <button type="button" className="footer-row" onClick={onSettings}>
        <span className={`status-dot ${connected === true ? 'online' : connected === false ? 'offline' : ''}`} />
        <span>{connected === null ? '连接中…' : connected ? '服务已连接' : '检查连接'}</span>
      </button>
      <button type="button" className="footer-row" onClick={onSettings}><span>⚙</span><span>设置</span></button>
    </div>
  </aside>;
}

function Composer({ inputMode, setInputMode, url, setUrl, transcript, setTranscript, busy, onCreateLink, onCreateManual, onSample }: {
  inputMode: 'link' | 'manual';
  setInputMode: (value: 'link' | 'manual') => void;
  url: string;
  setUrl: (value: string) => void;
  transcript: string;
  setTranscript: (value: string) => void;
  busy: boolean;
  onCreateLink: () => void;
  onCreateManual: () => void;
  onSample: () => void;
}) {
  return <div className="composer">
    <div className="composer-tabs" role="tablist" aria-label="输入方式">
      <button type="button" role="tab" aria-selected={inputMode === 'link'} className={`composer-tab ${inputMode === 'link' ? 'active' : ''}`} onClick={() => setInputMode('link')}>分享链接</button>
      <button type="button" role="tab" aria-selected={inputMode === 'manual'} className={`composer-tab ${inputMode === 'manual' ? 'active' : ''}`} onClick={() => setInputMode('manual')}>导入字幕</button>
    </div>
    {inputMode === 'link'
      ? <textarea className="composer-input" aria-label="视频链接" value={url} onChange={event => setUrl(event.target.value)} placeholder="粘贴 YouTube / B站视频链接，或直接粘贴分享文本…" rows={3} spellCheck={false} maxLength={4000} />
      : <textarea className="composer-input" aria-label="导入字幕文本" value={transcript} onChange={event => setTranscript(event.target.value)} placeholder={'粘贴 SRT、VTT 或普通逐字稿\n\n[00:00] 视频的第一段内容…'} rows={5} maxLength={60000} />}
    <div className="composer-actions">
      <button type="button" className="sample-link" onClick={onSample} disabled={busy}>体验内置样例</button>
      {inputMode === 'link'
        ? <Button label={busy ? '正在提交…' : '生成笔记 ↑'} onClick={onCreateLink} disabled={busy || !url.trim()} />
        : <Button label={busy ? '正在提交…' : '整理字幕 ↑'} onClick={onCreateManual} disabled={busy || !transcript.trim()} />}
    </div>
  </div>;
}

function Welcome({ composer }: { composer: ReactNode }) {
  return <div className="welcome">
    <div className="welcome-icon">✦</div>
    <h1>把长视频，变成好笔记</h1>
    <p>粘贴一个视频链接，或导入已有字幕。剩下的交给检索与总结。</p>
    {composer}
    <div className="welcome-features">
      <span>YouTube</span><span>Bilibili</span><span>SRT / VTT</span><span>带时间戳引用</span>
    </div>
  </div>;
}

type ChatMessage = { id: string; role: 'user' | 'assistant'; text: string; answer?: Answer; error?: string; durationMs?: number; createdAt?: string };

function ChatPanel({ task, api }: { task: Task; api: ReturnType<typeof makeApi> }) {
  const [question, setQuestion] = useState('');
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(true);
  const [startedAt, setStartedAt] = useState<number | null>(null);
  const [elapsed, setElapsed] = useState(0);
  const bottom = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let active = true;
    setLoading(true);
    void api.messages(task.id).then(items => {
      if (!active) return;
      setMessages(items.map(item => ({
        id: item.id, role: item.role, text: item.text, answer: item.answer,
        durationMs: item.durationMs || item.answer?.durationMs, createdAt: item.createdAt,
      })));
    }).catch(() => { if (active) setMessages([]); }).finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [api, task.id]);

  useEffect(() => { bottom.current?.scrollIntoView({ behavior: 'smooth' }); }, [messages, busy]);
  useEffect(() => {
    if (!busy || startedAt === null) return;
    const timer = setInterval(() => setElapsed((performance.now() - startedAt) / 1000), 100);
    return () => clearInterval(timer);
  }, [busy, startedAt]);

  const ask = async () => {
    const value = question.trim();
    if (!value || busy || loading) return;
    setQuestion('');
    const started = performance.now();
    const assistantId = `a-${Date.now()}`;
    const createdAt = new Date().toISOString();
    setStartedAt(started);
    setElapsed(0);
    setBusy(true);
    setMessages(current => [...current,
      { id: `q-${Date.now()}`, role: 'user', text: value, createdAt },
      { id: assistantId, role: 'assistant', text: '', createdAt },
    ]);
    try {
      const finalAnswer = await api.askStream(task.id, value, {
        onDelta: text => setMessages(current => current.map(message => message.id === assistantId ? { ...message, text: message.text + text } : message)),
        onAnswer: answer => {
          const duration = answer.durationMs ?? Math.round(performance.now() - started);
          setMessages(current => current.map(message => message.id === assistantId ? { ...message, text: answer.text, answer, durationMs: duration } : message));
        },
      });
      const duration = finalAnswer.durationMs ?? Math.round(performance.now() - started);
      setMessages(current => current.map(message => message.id === assistantId ? { ...message, text: finalAnswer.text, answer: finalAnswer, durationMs: duration } : message));
    } catch (error) {
      setMessages(current => current.map(message => message.id === assistantId ? { ...message, error: (error as Error).message, durationMs: Math.round(performance.now() - started) } : message));
    } finally {
      setBusy(false);
      setStartedAt(null);
    }
  };

  return <div className="chat-panel">
    <div className="chat-messages">
      {loading ? <div className="chat-loading"><Spinner /> 正在加载历史问答…</div> : null}
      {!loading && !messages.length ? <div className="chat-empty">
        <div className="chat-empty-icon">⌕</div>
        <p>就着这份笔记继续问。</p>
        <span>回答会附上字幕原文和时间点；证据不足时会明确说明。</span>
      </div> : null}
      {messages.map(message => {
        if (message.role === 'assistant' && !message.text && !message.answer && !message.error) return null;
        return <div key={message.id} className={`message ${message.role}`}>
          <div className="avatar">{message.role === 'user' ? '你' : '片'}</div>
          <div className="message-body">
            {message.text ? <p className="message-text">{message.text}{busy && !message.answer ? <span className="stream-caret" /> : null}</p> : null}
            {message.answer ? <AnswerMeta answer={message.answer} task={task} /> : null}
            {message.error ? <p className="error">{message.error}</p> : null}
            {message.durationMs !== undefined ? <p className="message-time">用时 {formatDuration(message.durationMs)}{message.createdAt ? ` · ${formatTime(message.createdAt)}` : ''}</p> : null}
          </div>
        </div>;
      })}
      {busy && !messages.some(message => message.role === 'assistant' && message.text && !message.answer) ? <div className="message assistant"><div className="avatar">片</div><div className="message-body"><div className="thinking"><Spinner /> 正在检索字幕… {elapsed > 0 ? `${elapsed.toFixed(1)} 秒` : ''}</div></div></div> : null}
      <div ref={bottom} />
    </div>
    <div className="chat-input-wrap">
      <textarea className="chat-input" aria-label="继续追问" value={question} disabled={loading} onChange={event => setQuestion(event.target.value)} onKeyDown={event => { if (event.key === 'Enter' && !event.shiftKey) { event.preventDefault(); void ask(); } }} placeholder="继续追问，例如：为什么需要字幕时间戳？" rows={1} maxLength={1000} />
      <button type="button" className="send-button" onClick={() => void ask()} disabled={busy || loading || !question.trim()} aria-label="发送">↑</button>
    </div>
  </div>;
}


function AnswerMeta({ answer, task }: { answer: Answer; task: Task }) {
  const verified = answer.citations?.filter(citation => citation.verified).length ?? 0;
  const total = answer.citations?.length ?? 0;
  return <div className="answer-meta">
    <div className="answer-labels">
      <span className={`mode-pill ${answer.mode}`}>{answer.mode === 'ai' ? 'AI 回答' : answer.mode === 'insufficient' ? '证据不足' : '原文摘录'}</span>
      {answer.mode === 'ai' ? <span className="verified-label">引用核对 {verified}/{total}</span> : null}
      {typeof answer.confidence === 'number' && answer.mode === 'ai' ? <span className="confidence">置信度 {Math.round(answer.confidence * 100)}%</span> : null}
    </div>
    {answer.evidence.length ? <div className="answer-evidence">
      {answer.evidence.map(item => <div key={item.id} className="evidence-item">
        <TimestampLink start={item.start} task={task} />
        <p>{item.text}</p>
      </div>)}
    </div> : null}
  </div>;
}

function Expandable<T>({ items, render, className = '' }: { items: T[]; render: (item: T, index: number) => ReactNode; className?: string }) {
  const [open, setOpen] = useState(false);
  const visible = open ? items : items.slice(0, 1);
  return <div className={className}>
    {visible.map((item, index) => render(item, index))}
    {items.length > 1 ? <button type="button" className="expand-button" onClick={() => setOpen(value => !value)}>
      {open ? '收起' : `展开其余 ${items.length - 1} 条`}<span>{open ? '↑' : '↓'}</span>
    </button> : null}
  </div>;
}

function SummaryView({ task }: { task: Task }) {
  if (!task.summary) return <div className="empty-state">这份笔记还没有摘要。</div>;
  const terms = task.summary.keyTerms ?? [];
  const modeNote = task.summary.mode === 'ai' ? 'AI 总结 · 建议结合原文核对' : '原文摘录 · 未调用模型';
  return <div className="note">
    <p className="note-overview">{task.summary.overview}</p>
    <section className="note-section">
      <h2>内容总结</h2>
      <Expandable items={task.summary.highlights} render={(point, index) => <article key={index} className="note-point">
        <span className="point-index">{String(index + 1).padStart(2, '0')}</span>
        <div>
          <p>{point.text}</p>
          <div className="note-meta"><TimestampLink start={point.start} task={task} /></div>
        </div>
      </article>} />
    </section>
    <section className="note-section">
      <h2>章节脉络</h2>
      <Expandable items={task.summary.chapters} render={(chapter, index) => <article key={index} className="chapter-card">
        <div className="chapter-head"><span className="chapter-index">{String(index + 1).padStart(2, '0')}</span><TimestampLink start={chapter.start} task={task} /><h3>{chapter.title}</h3></div>
        <p>{chapter.text}</p>
        {chapter.points?.length ? <ul className="chapter-points">{chapter.points.map((point, pointIndex) => <li key={pointIndex}>{point}</li>)}</ul> : null}
      </article>} />
    </section>
    {terms.length ? <section className="note-section">
      <h2>关键概念</h2>
      <Expandable className="term-grid" items={terms} render={term => <article key={term.term} className="term-card">
        <div className="term-head"><strong>{term.term}</strong>{term.start !== undefined && term.start !== null ? <TimestampLink start={term.start} task={task} /> : null}</div>
        <p>{term.definition}</p>
      </article>} />
    </section> : null}
    <div className="note-foot">
      <span>{modeNote}</span>
      {task.summary.durationMs ? <span>生成用时 {formatDuration(task.summary.durationMs)}</span> : null}
    </div>
  </div>;
}


function TranscriptView({ task, segments }: { task: Task; segments: Segment[] }) {
  return <div className="transcript">
    {segments.map(segment => <div key={segment.id} className="transcript-line">
      <TimestampLink start={segment.start} task={task} />
      <p>{segment.text}</p>
    </div>)}
  </div>;
}

function TaskPanel({ task, segments, api, busy, liveNote, onRetry, onAttach, onResummarize, transcript, setTranscript, onSettings }: {
  task: Task;
  segments: Segment[];
  api: ReturnType<typeof makeApi>;
  busy: boolean;
  liveNote: string;
  onRetry: () => void;
  onAttach: () => void;
  onResummarize: () => void;
  transcript: string;
  setTranscript: (value: string) => void;
  onSettings: () => void;
}) {
  const [tab, setTab] = useState<'summary' | 'transcript' | 'chat'>('summary');
  useEffect(() => { setTab('summary'); }, [task.id]);

  const cacheLabel = task.subtitleCached ? '复用缓存字幕' : task.videoModified ? '视频已更新，重新解析' : '';
  const parseLabel = task.videoParsedAt ? `解析于 ${formatDate(task.videoParsedAt)}` : '';

  return <div className="task-panel">
    <header className="task-header">
      <div className="task-kicker">
        <span className="platform-pill">{platformText[task.platform]}</span>
        <span className={`status-pill ${task.status}`}>{statusText[task.status]}</span>
        {cacheLabel ? <span className="cache-pill">{cacheLabel}</span> : null}
      </div>
      <div className="task-title-row">
        <div>
          <h1>{task.title}</h1>
          <p className="task-meta">{task.segmentCount} 段字幕 · {transcriptDetails(task)}{parseLabel ? ` · ${parseLabel}` : ''}{task.platform === 'sample' ? ' · 演示数据' : ''}</p>
        </div>
        {task.status === 'completed' ? <button type="button" className="resummarize" onClick={onResummarize} disabled={busy}>{busy ? '处理中…' : '重新整理'}</button> : null}
      </div>
    </header>

    {task.status !== 'completed' ? <div className="progress-panel">
      <div className="progress-head"><Spinner /><p>{task.message}</p></div>
      {['queued', 'processing'].includes(task.status) ? <div className="progress-track"><div className="progress-fill" style={{ width: `${task.progress}%` }} /></div> : null}
      {['awaiting_transcript', 'failed'].includes(task.status) ? <div className="recovery">
        {task.url ? <Button label={busy ? '正在提交…' : '重试自动处理'} variant="secondary" onClick={onRetry} disabled={busy} /> : null}
        <p>也可以手动补充字幕或逐字稿，继续生成笔记。</p>
        <textarea className="composer-input" rows={5} value={transcript} onChange={event => setTranscript(event.target.value)} placeholder="粘贴字幕或逐字稿…" maxLength={60000} />
        <Button label="导入字幕并继续" onClick={onAttach} disabled={busy || !transcript.trim()} />
      </div> : null}
    </div> : <>
      <nav className="result-tabs" role="tablist" aria-label="笔记视图">
        {(['summary', 'transcript', 'chat'] as const).map(key => <button key={key} type="button" role="tab" aria-selected={tab === key} className={`result-tab ${tab === key ? 'active' : ''}`} onClick={() => setTab(key)}>{key === 'summary' ? '重点与章节' : key === 'transcript' ? '原始字幕' : '继续追问'}</button>)}
      </nav>
      <div className="result-content">
        {tab === 'summary' ? <SummaryView key={task.id} task={task} /> : null}
        {tab === 'transcript' ? <TranscriptView task={task} segments={segments} /> : null}
        {tab === 'chat' ? <ChatPanel task={task} api={api} /> : null}
      </div>
    </>}
    <button type="button" className="settings-hint" onClick={onSettings}>连接与检索设置</button>
  </div>;
}

function SettingsDialog({ open, onClose, base, changeBase, connected, aiEnabled, acquisition, retrieval }: {
  open: boolean;
  onClose: () => void;
  base: string;
  changeBase: (value: string) => void;
  connected: boolean | null;
  aiEnabled: boolean;
  acquisition: AcquisitionStatus | null;
  retrieval: RetrievalStatus | null;
}) {
  const [address, setAddress] = useState(base);
  const [error, setError] = useState('');
  useEffect(() => { setAddress(base); setError(''); }, [base, open]);
  if (!open) return null;
  const connect = () => {
    try {
      const parsed = new URL(address);
      if (!['http:', 'https:'].includes(parsed.protocol)) throw new Error();
      changeBase(parsed.toString().replace(/\/$/, ''));
      onClose();
    } catch {
      setError('请输入有效的 http:// 或 https:// 地址');
    }
  };
  return <div className="modal-backdrop" role="presentation" onClick={onClose}>
    <div className="modal" role="dialog" aria-modal="true" aria-label="连接与设置" onClick={event => event.stopPropagation()}>
      <div className="modal-head"><h2>连接与设置</h2><button type="button" className="icon-button" onClick={onClose} aria-label="关闭">×</button></div>
      <div className="modal-body">
        <section>
          <h3>后端服务</h3>
          <p className="muted">网页与 API 需要互相可访问；默认连接当前主机名的 8790 端口。</p>
          <input className="text-input" value={address} onChange={event => setAddress(event.target.value)} spellCheck={false} aria-label="后台服务地址" />
          {error ? <p className="error">{error}</p> : null}
          <div className="modal-actions"><Button label="连接" onClick={connect} /></div>
        </section>
        <section>
          <h3>能力</h3>
          <div className="capability-row"><span>服务</span><strong className={connected ? 'ok' : ''}>{connected === null ? '连接中' : connected ? '已连接' : '未连接'}</strong></div>
          <div className="capability-row"><span>总结模型</span><strong>{aiEnabled ? '已启用' : '原文摘录模式'}</strong></div>
          <div className="capability-row"><span>字幕读取</span><strong>{acquisition?.ytDlpAvailable ? '就绪' : '未安装'}</strong></div>
          <div className="capability-row"><span>音频处理</span><strong>{acquisition?.ffmpegAvailable ? '就绪' : '未安装'}</strong></div>
          <div className="capability-row"><span>语音转写</span><strong>{acquisition?.asrConfigured ? '已配置' : '未配置'}</strong></div>
        </section>
        <section>
          <h3>存储与检索</h3>
          <div className="capability-row"><span>存储</span><strong>{retrieval?.database === 'postgres' ? 'PostgreSQL' : '本地 JSON'}</strong></div>
          <div className="capability-row"><span>索引</span><strong>{retrieval?.backend === 'elasticsearch' ? 'Elasticsearch' : '本地 BM25'}</strong></div>
          <div className="capability-row"><span>向量</span><strong>{retrieval?.embeddingConfigured ? '已配置' : '未配置'}</strong></div>
          <div className="capability-row"><span>重排</span><strong>{retrieval?.rerankConfigured ? '已配置' : '未配置'}</strong></div>
        </section>
        <p className="modal-footnote">演示环境：单用户，无账号隔离。更改地址仅在本次会话生效。</p>
      </div>
    </div>
  </div>;
}

function Workspace({ base, changeBase }: { base: string; changeBase: (value: string) => void }) {
  const api = useMemo(() => makeApi(base), [base]);
  const [inputMode, setInputMode] = useState<'link' | 'manual'>('link');
  const [url, setUrl] = useState('');
  const [transcript, setTranscript] = useState('');
  const [task, setTask] = useState<Task | null>(null);
  const [history, setHistory] = useState<Task[]>([]);
  const [segments, setSegments] = useState<Segment[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [connected, setConnected] = useState<boolean | null>(null);
  const [aiEnabled, setAiEnabled] = useState(false);
  const [acquisition, setAcquisition] = useState<AcquisitionStatus | null>(null);
  const [retrieval, setRetrieval] = useState<RetrievalStatus | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [liveNote, setLiveNote] = useState('');

  const refresh = useCallback(async () => {
    const [health, items] = await Promise.all([api.health(), api.list()]);
    setConnected(health.ok);
    setAiEnabled(health.aiEnabled);
    setHistory(items);
    setAcquisition(health.acquisition ?? null);
    setRetrieval(health.retrieval ?? null);
  }, [api]);

  useEffect(() => { let active = true; void refresh().catch(() => { if (active) setConnected(false); }); return () => { active = false; }; }, [refresh]);

  useEffect(() => {
    if (!task || !['queued', 'processing'].includes(task.status)) return;
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        const next = await api.get(task.id);
        if (disposed) return;
        setTask(next);
        setConnected(true);
        setError('');
        if (next.status === 'queued' || next.status === 'processing') timer = setTimeout(() => void poll(), 1200);
        else void refresh().catch(() => {});
      } catch (pollError) {
        if (disposed) return;
        setError((pollError as Error).message);
        setConnected(false);
        timer = setTimeout(() => void poll(), 3500);
      }
    };
    timer = setTimeout(() => void poll(), 400);
    return () => { disposed = true; clearTimeout(timer); };
  }, [api, task?.id, task?.status, refresh]);

  useEffect(() => {
    setSegments([]);
    if (!task?.segmentCount) return;
    let disposed = false;
    void api.transcript(task.id).then(items => { if (!disposed) setSegments(items); }).catch(itemError => { if (!disposed) setError(itemError.message); });
    return () => { disposed = true; };
  }, [api, task?.id, task?.segmentCount]);

  useEffect(() => {
    if (!task?.id || !['queued', 'processing'].includes(task.status)) {
      setLiveNote('');
      return;
    }
    setLiveNote('');
    const source = new EventSource(api.eventsUrl(task.id));
    source.addEventListener('note', event => {
      try {
        const data = JSON.parse((event as MessageEvent).data) as { text?: unknown };
        if (typeof data.text === 'string') setLiveNote(current => (current + data.text).slice(-12000));
      } catch {
        // Ignore malformed heartbeat/event payloads.
      }
    });
    return () => source.close();
  }, [api, task?.id, task?.status]);

  const run = async (action: () => Promise<Task>) => {
    if (busy) return;
    setLiveNote('');
    setBusy(true);
    setError('');
    try {
      const next = await action();
      setTask(next);
      setUrl('');
      setTranscript('');
      await refresh();
    } catch (actionError) {
      setError((actionError as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const newNote = () => {
    setTask(null);
    setSegments([]);
    setError('');
    setInputMode('link');
    setUrl('');
    setTranscript('');
  };

  const selectTask = (item: Task) => {
    setTask(item);
    setTranscript('');
    setError('');
  };

  const composer = <Composer
    inputMode={inputMode}
    setInputMode={setInputMode}
    url={url}
    setUrl={setUrl}
    transcript={transcript}
    setTranscript={setTranscript}
    busy={busy}
    onCreateLink={() => void run(() => api.create({ source: 'link', url }))}
    onCreateManual={() => void run(() => api.create({ source: 'manual', transcript }))}
    onSample={() => void run(() => api.create({ source: 'sample' }))}
  />;

  return <div className="app">
    <Sidebar history={history} activeId={task?.id} onNew={newNote} onSelect={selectTask} connected={connected} onSettings={() => setSettingsOpen(true)} />
    <main className="main">
      <header className="topbar">
        <div className="topbar-title">{task ? task.title : '新建笔记'}</div>
        <div className="topbar-actions">
          <span className={`connection-pill ${connected === true ? 'online' : connected === false ? 'offline' : ''}`}><span className="status-dot" />{connected === null ? '连接中' : connected ? '已连接' : '未连接'}</span>
          <button type="button" className="icon-button" onClick={() => setSettingsOpen(true)} aria-label="设置">⚙</button>
        </div>
      </header>
      {error ? <div className="toast" role="alert">{error}</div> : null}
      <div className="content">
        {task ? <div className="content-inner"><TaskPanel
          task={task}
          segments={segments}
          api={api}
          busy={busy}
          liveNote={liveNote}
          onRetry={() => void run(() => api.retry(task.id))}
          onAttach={() => void run(() => api.attach(task.id, transcript))}
          onResummarize={() => void run(() => api.resummarize(task.id))}
          transcript={transcript}
          setTranscript={setTranscript}
          onSettings={() => setSettingsOpen(true)}
        /></div> : <div className="content-inner welcome-wrap"><Welcome composer={composer} /></div>}
      </div>
    </main>
    <SettingsDialog open={settingsOpen} onClose={() => setSettingsOpen(false)} base={base} changeBase={changeBase} connected={connected} aiEnabled={aiEnabled} acquisition={acquisition} retrieval={retrieval} />
  </div>;
}

export default function App() {
  const [base, setBase] = useState(defaultApiUrl);
  return <Workspace key={base} base={base} changeBase={setBase} />;
}
