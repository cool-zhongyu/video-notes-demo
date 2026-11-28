# 片刻笔记（Video Notes Demo）

片刻笔记把视频字幕整理成带时间戳的笔记，支持对照原文追问。后端使用 Go，网页端使用 React 和 Vite。

网页端直接运行在浏览器里，不需要模拟器或原生构建。无需模型密钥、数据库、Redis 或视频账号即可运行样例。

[API 接口参考](docs/api.md) · [评测用例与运行方法](evaluation/README.md)

## 已实现

- 链接提交：接受 YouTube、youtu.be、B站、b23.tv 分享文本。
- 自动获取：优先读取视频现有字幕；没有可用字幕时尝试下载音轨，调用语音转写服务后继续生成笔记。
- 自动获取失败时显示原因，支持重试链接或手动补充字幕。
- 导入 SRT、VTT、`[00:00] 文本` 或普通逐字稿；单份最多 60,000 字符。
- 后台任务：排队、进度查询、错误反馈、历史记录、本地持久化、服务重启后重新处理未完成任务。
- 无总结模型密钥：原文摘录、章节分组、关键词检索。界面明确标识，不冒充 AI 语义总结。
- 有总结模型密钥：调用兼容 `chat/completions` 的模型，分段总结后合并全片；问答附来源片段。
- 来源标识：区分视频自带字幕、音轨转写、手动导入与内置样例；没有真实时间信息时不估算精确跳转点。
- 有来源视频链接和时间戳时，可尝试跳回平台对应位置。短链接和平台播放器是否准确定位由平台决定。
- 检索增强：小分块、BM25 + 向量混合召回、rerank、引用原文核对与“证据不足”拒答。

## 明确的 Demo 边界

收到线上视频链接后，任务自动排队，依次尝试 **现有字幕 → 音轨转写 → 摘要与问答**。已有可用字幕的视频不需要再次粘贴字幕，也不消耗语音转写额度。读取失败或字幕为空时会尝试音轨；如果平台内容不可访问、音轨不可获取或语音服务未配置，页面会给出原因，并保留重试和手动导入入口。

这条链路通过后端工具访问平台，不会继承浏览器的登录状态。公开视频也可能受平台风控、地区、登录权限或接口变化影响，不能保证所有链接都能读取。只处理你有权访问和处理的内容。本项目不绕过付费内容、DRM 或账号权限。**画面理解尚未实现**，字幕摘要不能覆盖无语音的视觉细节。

“体验内置样例”使用项目自带的 8 段教学文本，始终采用原文摘录模式，不对应任何线上视频。

这是单用户、本地演示：没有登录和用户隔离。所有访问该服务的人都能看到任务。不要直接部署到公网。任务原文和摘要保存在 PostgreSQL，`apps/api-go/data/tasks.json` 作为本地备份；字幕文件保存在 `apps/api-go/data/subtitles/`。API 密钥只在后端配置；启用总结模型后，字幕会发送到你配置的模型服务；启用语音转写后，音频片段会发送到你配置的语音服务。

任务队列仍是单进程串行队列（**不是 BullMQ**），因此只能运行一个 API 实例；元数据和字幕由 PostgreSQL 管理，检索由 Elasticsearch 承担。后续多实例部署时再替换为 BullMQ + Redis，网页端 API 不需改变。没有任务取消、跨实例锁、生产级鉴权或计费。

## 环境

- Go 1.25+（建议 1.27；未安装时可用 `pnpm setup:go` 装入项目 `.tools`）
- Node.js 22.13+（建议 Node 24 LTS，仅网页端和脚本需要）
- pnpm 11（项目锁定 11.25.0）
- Docker（可选；启用 PostgreSQL + Elasticsearch 时需要）

如果没有 pnpm，可先执行 `npm install -g pnpm@11.25.0`。

## 1. 安装

在此目录执行：

```sh
pnpm install
docker compose up -d
pnpm setup:media
pnpm setup:go
```

`docker compose up -d` 启动 PostgreSQL（5432）与 Elasticsearch（9200）。`setup:media` 安装链接处理所需的 yt-dlp 与 FFmpeg；`setup:go` 在系统没有 Go 时把官方工具链安装到 `.tools/go-sdk`。也可使用 `.env` 中的工具路径设置指向本机已有工具。媒体工具与模型密钥是两类配置：读取现有字幕不需要 ASR 密钥；音轨转写需要可用的语音服务。

## 2. 启动后端

```sh
pnpm api
```

默认监听 `0.0.0.0:8790`，健康检查：`http://localhost:8790/health`。启动时会连接 `.env` 中配置的 PostgreSQL 与 Elasticsearch，并自动建表、建索引；历史 `tasks.json` 会在数据库为空时导入一次。`pnpm build` 会生成 `apps/api-go/bin/api`，在 `apps/api-go` 目录运行它即可。

后端从 `apps/api-go/.env` 读取配置（启动时自动加载，已有的系统环境变量优先）。不存在时，把 `apps/api-go/.env.example` 复制为 `.env`；模型密钥填真实值，保持 `.env` 不进入版本控制。内置样例和手动导入在没有模型密钥时仍可体验，真实链接的音轨转写需要完成下方 ASR 配置。

## 3. 启动网页端

另开一个终端，在项目根目录运行：

```sh
pnpm web
```

访问 `http://localhost:8082`，点击 **体验内置样例**，然后查看重点、章节、原始字幕和追问。

也可选择 **分享链接**，粘贴 YouTube／B站链接后点击 **生成视频笔记**。页面会展示读取字幕、处理音轨、语音转写和生成笔记的进度。只有自动处理未能完成时，才需要重试或手动补充字幕。

选择 **导入字幕** 则可直接粘贴真实文本，跳过平台获取。无总结模型密钥时会生成原文摘录。

网页端默认连接 `http://当前主机名:8790`。如果后端不在同一主机或端口，可在 **连接设置** 临时修改，或在 `apps/web/.env` 中固定：

```dotenv
VITE_API_URL=http://192.168.1.10:8790
# 或者只改端口
VITE_API_PORT=8790
```

修改后需要重启 `pnpm web`。后端默认允许 `localhost:8082`、`127.0.0.1:8082` 跨域；使用其他端口或域名时，需要在后端 `CORS_ORIGINS` 增加对应来源。

## 4. 配置语音转写与总结模型

这两个服务分别配置，既可以使用同一供应商，也可以使用不同供应商。先在后端 `apps/api-go/.env` 填写语音转写服务：

```dotenv
ASR_BASE_URL=https://你的语音服务/v1
ASR_API_KEY=你的语音服务密钥
ASR_MODEL=该服务支持的转写模型标识
ASR_RESPONSE_FORMAT=verbose_json
```

项目默认示例使用硅基流动的 `https://api.siliconflow.cn/v1`、`FunAudioLLM/SenseVoiceSmall`，响应格式为 `json`。需要在 `.env` 填入自己的 `ASR_API_KEY` 才能使用；空白密钥不会自动获得语音服务。

B站分享链接会去掉 `?share_source=...&vd_source=...` 等跟踪参数，并修复全角问号导致的错误路径。B站视频没有现成字幕时，音轨 CDN 可能对未登录请求返回 `HTTP 567`；此时需要在 `.env` 配置 `BILIBILI_SESSION_TOKEN`（浏览器 Cookie 里的 SESSDATA）或更完整的 `YTDLP_COOKIES_FILE`。这不是 URL 格式问题，而是 B站对音频下载的登录/风控要求。

默认使用 OpenAI Whisper 兼容协议，服务需支持接收音频文件的 `POST /audio/transcriptions`。如果供应商只支持 JSON 文本输出，将 `ASR_RESPONSE_FORMAT` 改为 `json`；此时若响应没有时间信息，笔记会显示“未提供时间戳”，不会按字数编造时间。长音轨会经过压缩、切片并逐段上传，有真实分段时间戳时会合并片段偏移。

如果使用阿里云百炼 Qwen-ASR（例如 `qwen3-asr-flash`），设置：

```dotenv
ASR_MODE=qwen
ASR_BASE_URL=https://你的WorkspaceId.cn-beijing.maas.aliyuncs.com/compatible-mode/v1
ASR_MODEL=qwen3-asr-flash
ASR_LANGUAGE=zh
```

Qwen 模式会调用 `/chat/completions` 并上传 Base64 音频，而不是 Whisper 的 `/audio/transcriptions`；单段仍按 `ASR_CHUNK_SECONDS` 切分。

有现成字幕的视频直接使用字幕，不会调用语音转写接口；因此 ASR 未配置不影响这类视频的处理。

需要 AI 语义总结与问答时，再填写总结模型：

```dotenv
LLM_BASE_URL=https://你的模型服务/v1
LLM_API_KEY=你的密钥
LLM_MODEL=该服务支持的模型标识
```

单次模型请求默认超时 300 秒，可通过 `LLM_TIMEOUT_MS` 调整；大段详尽摘要需要更长时间。模型返回空响应/非 JSON 或上游 429/5xx 会自动重试，超时会明确提示，不会误报为“格式不正确”。

重启 `pnpm api` 使配置生效。总结服务需支持 `POST /chat/completions`、JSON 输出和 `response_format: { type: "json_object" }`。已完成任务不会自动重算，请重新提交链接或字幕。总结密钥缺失时使用原文摘录；已配置但模型调用失败时任务报错，不会悄悄替换成演示结果。

页面 **连接设置** 会显示字幕读取工具、音频处理工具、语音服务与检索能力是否就绪。仅“已配置”不代表密钥通过了供应商认证；真实请求失败时会在任务中提示。

媒体获取的可选配置如下，不需要的值保持空白：

```dotenv
# 留空时使用项目 .tools 目录里的 yt-dlp 与依赖中的 FFmpeg
YTDLP_PATH=
FFMPEG_PATH=
# 优先读取的字幕语言，按逗号分隔
YTDLP_SUBTITLE_LANGS=zh-Hans,zh-CN,zh,zh-TW,en
# 后端机器的 Netscape 格式 Cookie 文件
YTDLP_COOKIES_FILE=
# 需要时填写，例如 http://127.0.0.1:7890
YTDLP_PROXY=
```

如果平台要求登录，可配置后端机器的 Cookie 文件；需要代理的网络可配置工具代理。Cookie 必须来自你有权使用的账号，不会自动从浏览器传到服务器，也不要把 Cookie 或代理凭据提交到仓库。`setup:media` 会校验官方下载的 yt-dlp；FFmpeg 默认使用已安装的 `ffmpeg-static` 依赖。平台拒绝访问时保留手动导入路径。

长字幕按约 6,000 字符拆分，每段生成要点，再合并全片。字符阈值不等于 token 限额，选择模型时需留出足够的上下文。程序校验来源编号存在，但不能替代对语义准确性的核对。

问答检索单独分块：默认约 420 tokens、重叠 60 tokens，并在回答时扩展相邻块。未配置 embedding 时使用 BM25；配置后使用 BM25 + 向量召回，经 RRF 融合后再用 rerank 取前 5 条。回答会校验引用片段是否真实存在，并核对模型给出的 `quote` 是否逐字出现在字幕中；没有依据时返回 `insufficient`，不强行生成。

## 5. 检索与引用（Qwen，可选）

默认不配置也能问答：只使用 BM25 关键词召回。要让同义表达、缩写和跨语言问题也能被检索到，再配置 Qwen embedding 与 rerank：

```dotenv
# 阿里云百炼（把 sk-xxxx 换成真实 Key）
EMBEDDING_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1
EMBEDDING_MODEL=text-embedding-v4
EMBEDDING_API_KEY=sk-xxxx
EMBEDDING_BATCH_SIZE=10

RERANK_BASE_URL=https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank
RERANK_API_STYLE=dashscope
RERANK_MODEL=qwen3-rerank
RERANK_API_KEY=sk-xxxx
RERANK_TOP_N=5

RETRIEVAL_TOP_K=20
CHUNK_TARGET_TOKENS=420
CHUNK_MAX_TOKENS=600
CHUNK_OVERLAP_TOKENS=60
```

`sk-xxxx` 是占位符，代码会把它视为“未配置”，不会发起真实请求；填入真实 Key 并重启 `pnpm api` 后生效。

注意 `RERANK_BASE_URL` 必须是 **rerank 的完整端点**，不能直接复用 embedding 的 `compatible-mode/v1` 地址：使用 DashScope 原生接口时填 `.../api/v1/services/rerank/text-rerank/text-rerank`；使用 OpenAI 兼容接口时填 `.../compatible-api/v1/reranks` 并设置 `RERANK_API_STYLE=standard`。`/health` 的 `retrieval.embeddingConfigured` / `rerankConfigured` 会显示实际状态。

服务器模式下向量和全文索引写入 Elasticsearch；未配置 PostgreSQL/Elasticsearch 时退回本地 `data/index/<taskId>.gob` + BM25。embedding 失败只降级为 BM25，不会让笔记任务失败。使用其他兼容 `/embeddings` 与 `/rerank` 的服务时，修改 BASE_URL；OpenAI 风格的 rerank 可设置 `RERANK_API_STYLE=standard`。

## 6. 数据与检索服务（PostgreSQL + Elasticsearch）

项目按 RAGFlow 的分层方式管理“每个链接对应的字幕”：

```text
链接 → 视频身份（video_id）→ 字幕文件版本 → chunks → ES 索引
```

- **PostgreSQL**：`tasks`（任务快照 JSONB）、`videos`（按链接归一化）、`subtitle_files`（字幕版本与当前版本）、`chunks`（分块元数据）、`qa_messages`（追问会话记录）。
- **Elasticsearch**：`video_notes_chunks` 索引，保存 chunk 文本、时间戳、来源片段 ID、视频元数据和向量；中文使用 1–2 gram analyzer，同时保留 `standard` 子字段。
- **字幕文件**：`apps/api-go/data/subtitles/<video-id>/<sha256>.md`。同一视频的 `watch?v=`、`youtu.be`、`shorts` 等链接会归一到同一个 `video_id`；重新导入会保留历史版本，但只有一条 `is_current=true`。
- **字幕缓存**：提交同一链接时，先用 `yt-dlp --dump-single-json --skip-download` 检查视频元数据，只比较标题、时长、上传/修改时间和字幕轨道；签名一致就直接复用当前字幕文件，不再下载字幕或调用 ASR。只有视频确实变化时才重新解析。
- **解析时间**：`videos.last_parsed_at` 记录字幕生成时间，`last_checked_at` 记录最近一次链接检查时间；任务响应会带 `subtitleCached`、`videoModified`、`videoParsedAt`、`videoCheckedAt`，网页在标题下方展示。
- **笔记结构**：模型输出 `overview / highlights / chapters(points) / keyTerms`，按视频叙述顺序组织 8–12 个章节，保留具体案例、公司/人物、数字、时间和因果链，而不是压成抽象提纲。
- **笔记展示**：顺序为“概述 → 内容总结 → 章节脉络 → 关键概念”；每节默认显示 1 条，剩余条目通过箭头展开；底部显示生成用时。追问消息同样显示用时。界面不展示 s1/s16 这类内部片段编号，只用可点击的时间戳；没有真实时间就不显示。
- **追问记录**：每次问答写入 `qa_messages`，`GET /tasks/:id/messages` 可回放；回答带服务端 `durationMs`，网页显示“用时 x.x 秒”。
- **流式输出**：摘要生成期间通过 `GET /tasks/:id/events` 推送实时草稿片段；追问通过 `POST /tasks/:id/questions/stream` 逐字返回，结束后再返回带引用和置信度的完整回答。
- **去重**：同一个视频的多个任务只保留一份当前索引；重新解析会替换该视频的 chunks，不会重复堆叠。

启动依赖：

```sh
docker compose up -d
docker compose ps          # postgres 和 elasticsearch 应为 healthy
```

相关配置（`apps/api-go/.env`）：

```dotenv
DATABASE_URL=postgres://video_notes:video_notes@127.0.0.1:5432/video_notes?sslmode=disable
ELASTICSEARCH_URL=http://127.0.0.1:9200
ELASTICSEARCH_INDEX=video_notes_chunks
ELASTICSEARCH_VECTOR_DIMS=1024
```

`DATABASE_URL` 与 `ELASTICSEARCH_URL` 必须同时配置：只配一个会启动失败。两项都留空则退回本地 `tasks.json` + BM25，便于不装 Docker 时开发。

验证数据：

```sh
docker compose exec postgres psql -U video_notes -d video_notes \
  -c "select count(*) from tasks; select video_id, count(*) from subtitle_files group by video_id;"
curl -s 'http://127.0.0.1:9200/video_notes_chunks/_count'
find apps/api-go/data/subtitles -type f | head
```

旧任务或更换 embedding 模型后，可以重新索引：

```http
POST /tasks/:id/reindex
```

该接口会重写字幕文件、重建该视频的 chunks 和 ES 索引。

## 7. 构建网页

```sh
pnpm build:web
```

产物在 `apps/web/dist`，可交给 Nginx、Caddy 或任意静态服务器。构建时可通过 `VITE_API_URL` 指定后端地址；如果使用运行时的 **连接设置**，则不需要重新构建。

后端默认只允许本地 8082 来源跨域。部署到其他域名时，请同时修改：

- 网页构建/运行时的 `VITE_API_URL`；
- 后端 `.env` 的 `CORS_ORIGINS`。

## 验证

```sh
pnpm test        # 52 项 Go 测试
pnpm typecheck   # 网页端 TypeScript 检查
pnpm build:web   # 网页构建
```

也可以直接运行 `cd apps/api-go && go test -race ./...`。连接 PostgreSQL/Elasticsearch 的集成验证需要先 `docker compose up -d`。测试包括真实 FFmpeg 切片、字幕优先、音轨转写、重试、持久化恢复、分块/BM25/embedding/rerank 客户端和引用核对，并带一个本地 `recall@5` 评测冒烟测试；模型与平台接口测试使用本地替身，不消耗真实模型额度。真实平台检查中，YouTube 要求登录验证，B站返回 HTTP 412 风控；需要使用可访问的网络与必要的 Cookie 配置再次核验，不代表所有链接均可处理。

## 目录

```text
apps/api-go/                 Go 后端（标准库 net/http）
  main.go                    启动、.env 加载、优雅关闭
  server.go                  路由、CORS、JSON 错误响应
  store.go                   任务状态、单进程串行队列、JSON 持久化
  media.go                   平台字幕获取、音轨获取与转写编排
  asr.go                     FFmpeg 切片、云端转写与时间戳合并
  transcript.go              字幕解析、平台识别、内置样例
  intelligence.go            原文摘录、模型摘要、证据问答
  chunk.go                   检索分块（约 420 tokens、重叠 60）
  tokenize.go / bm25.go      中英文分词与 BM25 召回
  embedding.go               Qwen text-embedding-v4 客户端
  rerank.go                  qwen3-rerank 客户端
  retrieval.go               混合召回、RRF、邻居扩展、向量索引
  citation.go                引用原文核对与置信度
  db.go                      PostgreSQL 连接、迁移与任务/视频/字幕/分块/问答存储
  elastic.go                 Elasticsearch 索引、批量写入与混合检索
  rag.go                     RAG 写入、检索、rerank 与降级
  rag_hooks.go               任务完成后建索引、启动回填、重新索引
  subtitle_store.go          链接归一化、字幕 Markdown 文件版本管理
  cache.go                   同链接字幕缓存、视频元数据变更检测、解析时间
  tooling.go                 yt-dlp / FFmpeg 发现与调用
  model.go                   与网页端共享的 JSON 数据结构
  *_test.go                  52 项接口、检索与处理链测试
apps/web/                    React + Vite 网页端
  index.html
  vite.config.ts
  src/main.tsx               入口
  src/App.tsx                工作台、历史、设置、摘要/字幕/追问
  src/api.ts                 后端 API 客户端
  src/styles.css             页面样式
packages/shared/             前后端共享的 TypeScript 类型
scripts/go.mjs               定位 Go 工具链并执行 run / test / build
scripts/setup-go.mjs         下载并校验官方 Go 工具链
scripts/setup-media.mjs      下载并校验 yt-dlp、准备 FFmpeg
docker-compose.yml           PostgreSQL + Elasticsearch 本地依赖
```

Go 后端与网页端保持 HTTP 契约不变。接口错误沿用 `{ statusCode, message, error }` 结构。
