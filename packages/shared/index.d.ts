export type TaskStatus = 'awaiting_transcript' | 'queued' | 'processing' | 'completed' | 'failed';
export interface Segment {
  id: string;
  start: number | null;
  end: number | null;
  text: string;
}
export interface Evidence {
  text: string;
  evidenceIds: string[];
  start: number | null;
}
export interface Chapter extends Evidence { title: string; points?: string[] }
export interface KeyTerm { term: string; definition: string; evidenceIds?: string[]; start?: number | null }
export interface Summary {
  overview: string;
  highlights: Evidence[];
  chapters: Chapter[];
  mode: 'extractive' | 'ai';
  tldr?: string;
  keyTerms?: KeyTerm[];
  durationMs?: number;
}
export interface Task {
  id: string;
  title: string;
  url?: string;
  platform: 'youtube' | 'bilibili' | 'import' | 'sample';
  status: TaskStatus;
  progress: number;
  message: string;
  createdAt: string;
  updatedAt: string;
  segmentCount: number;
  hasTimestamps: boolean;
  transcriptSource?: 'platform' | 'asr' | 'manual' | 'sample';
  subtitleLanguage?: string;
  timestampSource?: 'platform' | 'asr' | 'unavailable';
  summary?: Summary;
  subtitleCached?: boolean;
  videoParsedAt?: string;
  videoCheckedAt?: string;
  videoModified?: boolean;
}
export interface CreateTaskInput {
  source: 'sample' | 'link' | 'manual';
  url?: string;
  title?: string;
  transcript?: string;
}
export interface Answer {
  text: string;
  evidenceIds: string[];
  evidence: Segment[];
  mode: 'extractive' | 'ai' | 'insufficient';
  confidence?: number;
  citations?: { segmentId: string; quote: string; verified: boolean }[];
  durationMs?: number;
}
export interface QAMessage {
  id: string;
  role: 'user' | 'assistant';
  text: string;
  answer?: Answer;
  durationMs?: number;
  createdAt: string;
}
