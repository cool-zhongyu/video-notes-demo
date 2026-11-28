# 片刻笔记 API

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/health` | 服务健康、模型配置、检索能力与媒体工具就绪状态 |
| GET | `/tasks` | 全部演示任务 |
| POST | `/tasks` | `{source: "sample"}`、`{source: "link", url}` 或 `{source: "manual", transcript}` |
| GET | `/tasks/:id` | 状态、进度和摘要 |
| GET | `/tasks/:id/transcript` | 带来源编号的字幕片段 |
| POST | `/tasks/:id/transcript` | `{transcript}`，为等待或失败的任务补充字幕 |
| POST | `/tasks/:id/retry` | 重试等待或失败的链接任务 |
| POST | `/tasks/:id/questions` | `{question}`，检索字幕并回答，附引用、置信度、`durationMs` 或 `insufficient` |
| POST | `/tasks/:id/questions/stream` | SSE 流式问答：`status`、`delta`、`done`、`error` 事件 |
| GET | `/tasks/:id/events` | SSE 摘要生成实时草稿：`note` 事件 |
| GET | `/tasks/:id/messages` | 该任务的追问/回答记录，含保存的引用与耗时 |
| POST | `/tasks/:id/resummarize` | 用当前笔记结构重新生成已完成任务的摘要 |
| POST | `/tasks/:id/search` | `{query, topK}`，仅检索并返回分块、BM25/向量/RRF/rerank 分数 |
| POST | `/tasks/:id/reindex` | 重写该任务字幕文件并重建 PostgreSQL/Elasticsearch 索引 |
| GET | `/tasks/:id/chunks` | 查看该任务的检索分块 |

链接任务状态：`queued → processing → completed`；内容获取未能完成时进入 `awaiting_transcript`，其他处理错误进入 `failed`。重试链接或补充字幕后重新排队。

后续可增加关键帧和画面理解、跨视频知识库、Agentic 多轮检索、账号隔离、正式队列及更完整的平台兼容性测试。平台获取失败时保留“等待字幕”的降级路径。
