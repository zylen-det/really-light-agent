# Truly Lightweight Agent

設計規格與實作指引 · 2026-12-02

## 1. 目的與設計原則

開發一個真正輕量、開箱即用的 Go Agent Harness，兼顧日常互動使用與大量並行任務。輕量化同時指 Runtime 資源、Prompt / Context 成本及使用與維護的複雜度，不只是執行檔大小。以 20 個並行 Agent 為主要負載場景，避免每個 Session 重複初始化昂貴資源，避免閒置時無意義的 CPU 工作，並盡量維持 Prompt Cache 命中率。

產品必須提供原生 BYOK、基本 coding tools、browser use、web search/fetch、MCP 與 Skills/Plugins 支援，以及乾淨的 Fullscreen TUI。使用者能從不同 Frontend 接續同一個正在執行的 Session，不需要 branch 或 fork。TUI 原生顯示 TPS、TTFT、Context 使用量，並提供長對話導航。

優先重用成熟實作：參考 Crush 的 Go Runtime 與 Client-Server 分離、Codex 的 Agent 行為與工具排程、Pi 的 Session/Context Management、Oh My Pi（OMP）的 Hashline、Tool Discovery、Cache-aware Pruning，以及 OpenCode 的 Provider 管理體驗。對低影響細節採用成熟預設或省略，不為尚未出現的問題建立抽象層。本文描述目的、必要行為與已確立的技術選擇；未指定的 package、interface、函式簽名、資料結構細節由實作者依現有程式碼與測試決定。

## 2. 整體架構

使用 Go，採 Shared Backend Server + Separate Frontend。Backend 是 Session、Agent 執行狀態、權限與設定的唯一權威來源。多個 Session 可在同一 Backend 並行執行，Frontend 可以是官方 Fullscreen TUI、非互動 CLI、Web/Mobile Client 或第三方 ACP Client。前端不擁有 Agent Loop；前端斷線、切換裝置或關閉，不應中斷正在執行的 Turn。

```text
Official TUI / CLI / Web / Third-party ACP Clients
                    │
         JSON-RPC 2.0 over WebSocket / stdio
                    │
           Thin ACP Adapter + Extensions
                    │
     Native Go Runtime (ACP-aligned internal schema)
                    │
 Session / Context / Provider / Tools / Event Dispatch
                    │
              Fantasy Agent API
                    │
 JSONL History / Ordinary Output Files / Config / Credentials
```

採用 Fantasy Agent API 作為模型請求、工具執行與 Agent Loop 的基礎，使用 Catwalk 作為 Model Registry。不要重寫已經能由 Fantasy 完成的功能。Runtime 內部使用普通 Go 呼叫與事件，不使用 RPC、不做不必要的序列化。可安全共享的 registry、HTTP transport、provider 資源等直接共享；有 Session 或專案特定狀態的資源維持隔離。依實際 library 並行安全性及資源所有權決定，不強制建立 Global/Workspace/Session 三層通用 Resource Manager。

## 3. Protocol 與 Frontend 通訊

對外使用單一 ACP 相容 API，主要 Transport 為 WebSocket，另提供 stdio 以支援第三方 Client。使用 JSON-RPC 2.0，無需另引入通用 RPC Framework 或自訂 REST API、SSE。官方 Client 也使用這套協議。JSON-RPC 封裝成本相對於 JSON 序列化及跨程序通訊預期很小，尚未實測，不為此維護第二套 API。

自行實作薄 ACP Adapter，不依賴 ACP Go SDK。內部 schema 的欄位、事件與資料結構盡量貼近 ACP v2，以降低 mapping 成本，但不犧牲 Runtime 的合理性，也不讓內部依賴 ACP、JSON-RPC 或 transport。Adapter 處理 envelope、request routing、response correlation、雙向 request/notification、錯誤與必要的語義轉換。依官方版本化 schema 與行為規範實作，以 v2 為主要目標，提供必要的 v1 stdio 相容。Schema 是資料契約，不足以單獨確定 prompt、cancel、resume 等生命週期語義。採用時固定實際支援的規格版本；WebSocket remote transport 依當時適用的官方規格或 RFD，不宣稱尚未驗證的第三方 transport 相容性。

標準 ACP 能涵蓋的 prompt、streaming、tool updates、permission、cancel、model/reasoning config、session lifecycle 等優先使用標準操作；特有功能使用最少量 custom methods 或 metadata，例如 session tree/branch/history retrieval、provider provisioning、MCP/skills 管理、TPS/TTFT。自訂名稱與欄位在實作時依 ACP extension 規範決定。不要為所有內部操作建立對外 API。

每次提交訊息為獨立 request，v2 prompt 接受後即確認，執行進度由後續事件傳送。長連線支援雙向操作及多 client 訂閱。v1 的 prompt response 生命週期由 adapter 依規格轉換。遠端連線需要明確授權；本地預設不對外公開服務，遠端使用安全傳輸及身份驗證。憑證不得進入一般 log、Session history 或廣播事件。

## 4. Session、跨 Client 同步與 Lifecycle

參考 Pi 的 append-only JSONL Session Tree。每筆 entry 保有 ID 與 parent ID，active leaf 決定目前分支；保留完整原始歷史，Context View 與歷史分離。每個 Session 擁有自己的 working directory、模型設定、Context、工具狀態與執行狀態，不依賴程序全域 cwd 或可互相覆寫的環境變數。

- `/new` 建立新 Session；`/resume` 接續既有 Session；`/tree` 瀏覽樹並切換 active branch；`/fork` 建立獨立 Session。Branch 與 Fork 不代表檔案系統回滾，不實作 checkpoint 或自動 undo。
- `/jumpto` 只是 Frontend viewport 跳轉，不改變 active branch 或模型 Context；缺少歷史時按需向 Backend 取得資料。
- Session History 放在一般 JSONL 檔案中，長 command output 放在同一 Session 的普通檔案中。每個 Session 單一序列化寫入路徑，完成的訊息與工具結果 append，不逐 token 寫入歷史。處理不完整尾端及意外中止狀態，不能自動重跑可能有 side effect 的工具。
- 不維護永久全歷史 RAM index。Resume、tree、jump/history retrieval 時掃描 JSONL 並建立必要的暫時 byte-offset index，按需讀取內容，操作結束釋放不再需要的索引。保留 active context 與執行所需狀態即可；Go heap 釋放不保證 OS RSS 即時下降。

多個 Frontend 能同時觀察同一 Session，看到一致的訊息、tool updates、usage、pending permission 與執行狀態。目前實作中，任一已連線的 Frontend 皆可回應 pending permission，Runtime 以先到者為準完成授權並廣播狀態更新。任意 Frontend 斷線後 Agent 繼續執行；重新連線從缺失歷史與當前狀態接續 live events，不複製 Session 或重新執行 Turn。使用必要的 event sequence/cursor、當前 message buffer、tool state 及 permission state 實現同步；snapshot 與 live subscription 交接不能漏掉或重複應用事件。慢速訂閱者不能阻塞 Agent，需可重新同步；不引入 Redis、message broker 或完整 Event Sourcing Framework。

同一 Session 同時只執行一個 Agent Turn，支援 Queue 與 Steer，行為參考 Codex：Queue 等當前 Turn 完成後執行；Steer 將使用者的新訊息在安全的 step boundary 注入後續推理，並保留於後續 Context 與 History。兩者應有明確操作語義，避免並行 Client 的 request 重試造成重複執行。不同 Session 可並行。權限回覆、cancel、branch switching 等並行操作需有一致的結果，執行中切換分支不能破壞目前 Turn。

Backend lifecycle 可配置 Persistent 或 Auto Shutdown；有執行中的 Turn、排隊任務或必要工作時不得因最後一個 Frontend 離線而退出。閒置時可按設定退出；預設值依合理使用體驗選擇。啟動時只讀取必要設定、metadata 並註冊基本工具；昂貴資源首次使用才初始化。使用 Go context 管理 process/session/turn/tool cancellation，取消 Turn 後 Session 仍可用。清理本身擁有的子程序、連線及資源；不可因取消就回滾已完成的檔案變更，也不可關閉使用者原有 browser。正常退出完成必要持久化。無預配置 worker pool、無無意義的週期背景任務。

## 5. Context Management

採 Pi 的 Context Compaction 與 OMP 的 Cache-aware Tool Pruning。目標是減少實際傳給模型的無效 token，同時保護 Prompt Cache prefix，而非追求最短 prompt。原始 Session History 不得被 Pruning/Compaction 破壞；Model Context View 是從當前分支歷史及必要摘要組成的獨立視圖。

Pruning 主要針對已被新版本 read 取代的舊 tool result、已失去用途的輸出、過長的低價值歷史結果。保留必要的 tool call/result 結構與簡短占位資訊，避免破壞 provider 訊息契約。保護近期上下文；只有 Context 接近上限、cache 可能過期、或剪枝位置靠近尾端等情況才積極處理，避免為了減少少量 token 而使大量 cached prefix 失效。Provider TTL 未知時採保守策略，閾值優先參考 OMP 的成熟實作，不另發明多種 pruning 策略。

Compaction 在空間不足時參考 Pi 將較舊對話摘要化，保留近期訊息、必要檔案與工作資訊。摘要作為歷史中的可追蹤記錄，而非覆寫原始訊息。每次模型 request 前檢查 token budget，預留輸出空間與必要工具結果；不能只在收到 context overflow 後處理。不額外引入 Agent-managed Notes、手動 new_context、背景 speculative compaction 或多策略管理框架。

Fantasy 的 PrepareStep 可用於調整 Messages、System、Tools/ActiveTools 等；注意它可能每個 step 重新組合 initial prompt 與 response messages。Pruning、Compaction 和 Steer 的變更必須在後續 step 持續生效，參考 Crush 的 prompt insertion/reapplication 行為。優先採用 Fantasy Agent API；若實際整合證明某功能受限，針對具體阻礙作最小調整，不預先重寫 Agent Loop。長 Turn 中原始 prompt/step 結果是否造成額外 retained memory 需實測。

## 6. Provider、BYOK 與 Model Registry

採 Fantasy + Catwalk，直接使用 Catwalk 的 provider/model metadata，不再合併 models.dev 作為第二 registry。預設 catalog 本地可讀，啟動不依賴網路；按需 refresh。中繼資料以 provider 回傳為第一級：built-in provider 用 baked-in Catwalk metadata 離線可用；custom endpoint（如 llama.cpp 等 OpenAI-compatible server）於 connect 時向 provider 自身的 `/models` 端點做 discovery，把 server 回報的中繼資料寫入 catalog，server 未宣告 reasoning 等級時提供標準等級（low/medium/high）由 server 裁決，catalog 僅作離線後備與使用者覆寫，永不否決 server 回報。Provider 的連線及 client 延遲初始化，只有安全可共享的 instance/transport 才跨 Session 共享。支援 Fantasy 實際提供的 API protocols，讓 provider 名稱與協議分離，以支援標準服務及自訂 OpenAI-compatible endpoint（如 llama.cpp）。

原生 BYOK 體驗參考 OpenCode：新增/移除 Provider、管理 API Key、可用時使用官方 OAuth、配置 Base URL、協議、自訂 Model ID 與必要 metadata（context window、max output、reasoning capabilities 等）。模型、provider、reasoning 可在 TUI/CLI 選擇。模型選項可用 provider/model ID 表達，依目前能力更新可選 reasoning。Provider provisioning 也走 ACP custom methods，不另外建立本地專用管理協議或 REST API；不強制實作尚未穩定的官方 Provider RFD。第三方 client 可使用已配置模型，不保證理解 provisioning extensions。

Credential storage 與一般 config/history 分離，使用受保護的本地儲存或 OS credential store，允許安全的環境變數設定；不將 secret 回傳給一般查詢。設定更新不應干擾執行中的 request，下一個適當時機使用新配置。Usage 統一處理 input/output/cache read/cache write/reasoning 等欄位，缺失資料不可當成零或重複計算。支援與否依實際 provider 能力，避免虛構 metadata。

## 7. Native Tools 與 Tool Calling

基本工具為 read、edit、write、grep、glob、command。使用成熟實作與 ripgrep 等現有高效工具，不重新發明 shell 或搜尋引擎。以 native function calling 為基礎：基本工具直接暴露，已啟用的 MCP server 工具於啟用或 Session 啟動時透過 `ListTools` 取得 schema 並以 `mcp__<server>__<tool>` 原生注入模型工具清單（取代早期曾規劃的 `xd://` virtual device discovery）；不引入 Code Mode/JS orchestration runtime 或 BM25 discovery 作為額外方案。Skills 透過 `@skill` prompt-time expansion 與 `/skill` 管理使用。

### File tools

採用 OMP 的 file-level Snapshot Tag + Line Number Hashline 方向：每份檔案版本共用一個 tag，read 與 grep 產生一致的 anchors，可直接用搜尋結果定位 edit。Edit 驗證檔案當前版本，過時 anchor 拒絕並要求重讀；成功後提供新版本定位資訊。內部 hash、tag 長度、range/multi-range/raw read、輸出限制等採成熟實作，不建立檔案版本資料庫、歷史 snapshot 或自動復原機制。檔案實際修改與 Session Tree 相互獨立。

Revision-aware Read：同一請求、同一檔案 revision，且先前完整結果仍在實際 Model Context 時，可以回傳 Unchanged。檔案變更則回傳完整請求範圍，不傳 delta；不同範圍、先前結果已被 pruning/compaction 移除、或強制重讀時正常回傳資料。Grep 使用 ripgrep（結構化輸出）及與 read 一致的 anchor formatter。不要為了省 token 讓模型依賴已不存在的內容。

### Command 與排程

Command 允許平行執行。長輸出採 bounded buffer，完整超限輸出直接存至普通檔案，模型看到總字數/大小、檔案路徑與 head/tail preview，可直接使用 read/grep 存取。不引入特殊 URI、CAS、資料庫或 snapshot 系統管理輸出。路徑可放在 Session outputs 目錄；限制與清理由成熟實作決定。取消時清理所擁有的 process tree。

read/grep/glob/web/command 等可平行工具按需以 goroutine 執行；edit/write、具可變共享狀態的 browser/MCP 操作依其安全性採 exclusive 或適當序列化。不可假設所有 command 都是唯讀；平行 command 可能存在檔案競爭，不額外建立通用 dependency graph。使用必要的 per-resource synchronization，保留工具結果與原始呼叫的正確關聯。Fantasy 提供的 parallel/sequential 工具行為需核對混合批次語義，避免把個別工具標記誤當全域互斥保證。工具 permission/trust、參數驗證、錯誤處理及取消統一由 Runtime 管理，不能因 transport、discovery 或 headless mode 而繞過。

## 8. Browser 與 Web Tools

Browser use 支援 attach 至使用者明確授權的既有 browser，以及 standalone（headed/headless 依適用設定）。模型看到同一 browser tool、相同參數/操作語義、element reference 與錯誤形式；attach/standalone 差異由 Runtime config 處理。首次使用才啟動或建立連線。使用成熟 Go browser automation library，遵守 browser remote-debugging 與正常授權機制，不繞過安全限制；隔離不同 Session 的操作狀態，關閉時只清理自己擁有的資源。不需要建立 Desktop App 才能實現 browser use。

Web search 採統一 provider interface，支援 Exa、TinyFish、自訂 provider，及可選的本地 fallback（不強制安裝）。實作時核對當前官方 API、認證與可用性，不假設免費額度或未驗證 endpoint。Web fetch 以 HTTP fetch + 內容擷取為主，限制輸出與資源用量，按需使用 browser 處理需要渲染的頁面。外部網頁、搜尋結果與工具回覆是資料，不得自行提升為系統指令。

## 9. Ecosystem

採 Agent Skills（SKILL.md metadata → instructions → resources）與 MCP；優先採用既有規格與官方 Go MCP SDK（modelcontextprotocol/go-sdk），核對 stdio、Streamable HTTP 及必要的相容 transport/auth 支援。Skills 可使用相容的 global/project 路徑（例如 ~/.agents/skills/、.agents/skills/），先載入 metadata，需要時才讀取完整內容與資源。

MCP startup 載入設定；已啟用的 trusted server 於啟用或 Session 啟動時連線、分頁取得 `ListTools` schema 並快取，停用時關閉連線並從模型工具注入移除。已建立連線依 server state 與安全性重用，保持專案/Session 隔離。專案提供的配置與可執行內容需先取得信任/授權，MCP tool 呼叫在 ask mode 下統一經過使用者授權。

支援輕量級 Go 生命週期 Hooks（`PreTool`、`PostTool`、`TurnEnd`），以零閒置記憶體與零額外 context token 為前提在 Runtime 內執行（例如內建 `rtk` 命令最佳化即透過 `PreTool` hook 掛載）；不提供外部語言或動態載入的 native plugin hook runtime。

## 10. TUI 與 CLI

採 Bubble Tea v2.2.0 作為選型基準，使用 Fullscreen/AltScreen 與原生 renderer，Codex 式極簡單欄介面。避免過多裝飾、側欄、每個工具獨立重型 UI。必要的輸入、狀態、權限、工具進度及歷史導航應清楚。長工具輸出預設收合，需要時展開或讀取普通輸出檔案。前端從 Backend 取得必要歷史，使用 virtualized viewport、可見範圍渲染與有界 layout cache，不把全部歷史或 rendered blocks 常駐 RAM。`/jumpto`、`/tree` 使用按需歷史存取。

Streaming 採事件合併及預設 20 FPS cap，可配置；首 token、重要狀態變更應盡快呈現。避免輸入 batching 與 renderer 排程造成不必要的雙重延遲。無更新時不週期重繪。不要停用原生終端 scroll diff 來追求單一指標。使用必要的 Bubbles/Lip Gloss 功能，不因 UI 生態而引入無用元件。

原生顯示 TPS、TTFT、Context used/max。TTFT 以模型 request 開始至首個實際生成 token/chunk 觀測，TPS 以有效 decode 區間與 token count 計算，排除工具等待及 TTFT；provider 未提供逐 token 計數時使用明確標示的估算，完成後以可取得的 usage 修正。不將 chunk 數直接當 token 數；Context 使用量依 provider usage 或估算與 Catwalk/custom metadata，說明估算或缺失。UI 自身接收/繪製延遲不應混入 provider TPS/TTFT。

Headless CLI 為一等使用方式：支援直接傳入 prompt、結構化輸出（例如 --json）、resume 指定 Session，不初始化 TUI。互動命令提供 connect/disconnect/model/reasoning/new/resume/tree/fork/jumpto/compact/context/mcp/skills/help/settings/exit 等必要操作；具體命名依既有習慣與實作合理性決定。官方 CLI/TUI 使用同一 ACP 通訊介面，無需另一個 Native Remote API。

## 11. 效能依據與驗收

### 已有 Benchmark

早期 Agent 比較（使用者提供的實測摘要，20 個獨立 instances，總 PSS）：Crush 758 MiB、Pi 1,435 MiB、Codex 1,566 MiB、OpenCode 6,874 MiB；startup median 分別為 198、379、301、3,100 ms。這支持以 Go/Crush 作為參考，但不代表差距全部來自語言，也不能直接套用到新版 Shared Backend。原始報告位於本地專案 benchmark 目錄，本文未獨立重查其原始樣本。

2026-12-02 TUI Benchmark（使用者提供 REPORT(2).md）：i5-14600K、約 31 GiB RAM，216 trials / 2,592 instances 全部通過輸出驗證。比較 Bubble Tea v2.2.0、Tcell v3.6.0、Lux v0.1.0 cached 等合理 adapter，選擇 Bubble Tea 的原因是長歷史導航 CPU、allocation、terminal output 與成熟 UI 生態。

| 20 instances 情境 | Bubble Tea | Tcell | Lux cached |
|---|---:|---:|---:|
| Idle PSS（120×40，1k messages） | 202.4 MiB | 162.2 MiB | 196.4 MiB |
| Idle CPU（同上） | 1.36% | 0.41% | 2.47% |
| Stream CPU（240×80，10k messages，20 FPS） | 178.3% | 92.8% | 228.7% |
| Scroll CPU（同尺寸與 FPS） | 177.1% | 407.0% | 515.2% |
| Jump CPU（同尺寸與 FPS） | 203.3% | 251.6% | 498.7% |
| Scroll allocation（60 FPS，3 秒操作） | 78.56 MiB | 6485.18 MiB | 3.24 MiB |
| Scroll terminal output（同上） | 0.469 MiB | 49.792 MiB | 0.477 MiB |

100% CPU 為一個 logical core。Bubble Tea 大畫面 20 FPS 的 P95 約 52–54 ms，未達嚴格 50 ms deadline；這是可接受的選型取捨，不宣稱它各項皆優。測試用合成歷史與共用 virtual row index，active window 3 秒，延遲終點為完整畫面抵達 PTY；沒有涵蓋完整 Agent、長時間串流、Markdown/Unicode、實際 terminal emulator CPU/GPU。保留原有 TUI 報告，無須重新進行選型。

### 實作後驗收方向

- 同一 Backend 下 1/5/20 並行 Session，測量 startup、idle、streaming、tool execution 的總 PSS/private/RSS、CPU time、allocation/GC，分別測 headless 與 TUI，避免只測單一 process 或把共享記憶體重複計入。對照既有 benchmark，描述負載與版本差異。以降低資源使用為目標，不將先前未定案的數值預算當成硬性承諾。
- 比較 Context pruning/compaction/revision-aware read/discovery 的 input tokens、cached/uncached tokens、額外模型請求與品質；測試 cache prefix 穩定性與跨 step 持續性，驗證 tool result 被 prune 後不會錯誤回傳 Unchanged。
- 測試多 Client 同一 Session 的同步、斷線後接續、慢速 Client、重試去重、Queue/Steer、cancel、permission routing、branch/fork、Backend 自動退出及子程序清理。確認前端關閉後工作仍能完成。測不同 Session 的 working directory、設定與工具資源隔離。
- 依 ACP 官方版本化 schema、行為文件及可用 TCK 驗證 v1/v2；另外測 WebSocket、extensions、遠端授權及實際第三方 client 相容性。TCK 不代表所有 transport 與多 client 行為皆已驗證。
- TUI 整合測 Unicode、Markdown、resize、input editing、長時間 streaming、scroll/jump 與畫面正確性，量測實際 event-to-PTY 延遲及 frame drops。測試不得要求所有中間 token 都形成獨立畫面；允許合併，但不得遺失最終內容或重要狀態。

## 12. 實作策略與參考來源

整體規格確立後統一實作，不逐一重新選型。參考以下上游專案的實際原始碼與官方文件；具體版本、路徑及 API 名稱以實作時 checkout 為準。先確認授權條款，保留必要 attribution；能使用現有 library 就不重寫，能借鑑小型成熟機制就不引入整套 framework。

| 參考 | 用途 |
|---|---|
| [Crush](https://github.com/charmbracelet/crush) | Go/Fantasy 整合、Backend/Frontend 分離、prompt insertion、資源生命週期 |
| [Fantasy](https://github.com/charmbracelet/fantasy) | Agent API、providers、step hooks、工具執行與 streaming |
| [Catwalk](https://github.com/charmbracelet/catwalk) | Provider/model metadata |
| [Codex](https://github.com/openai/codex) | Queue/Steer、工具排程、command output、極簡互動 UI |
| [Pi](https://github.com/earendil-works/pi) | Session Tree JSONL、branch/fork、Compaction |
| [Oh My Pi](https://github.com/can1357/oh-my-pi) | Hashline、revision-aware tools 相關參考、cache-aware pruning |
| [OpenCode](https://github.com/anomalyco/opencode) | BYOK 與 provider/model 選擇體驗 |
| [ACP](https://github.com/agentclientprotocol/agent-client-protocol) | 官方 schema、protocol 語義、版本與 extensions |
| [ACP TCK](https://github.com/agentclientprotocol/acp-tck) | 協議相容性測試（依可用版本） |
| [Bubble Tea](https://github.com/charmbracelet/bubbletea) | Fullscreen TUI 與原生 renderer |
| [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) | MCP transport/client |
| [Agent Skills](https://agentskills.io/) | Skills 格式 |

前面討論中的 Fantasy/ACP API 能力屬於靜態研究結論，尚未完成本專案的編譯與整合驗證；ACP v2/remote transport 版本演進、OMP 具體 URI 與演算法、Plugins manifest、Provider 支援等需實作時核對上游。若發現實際 API 差異，優先保留本文件已定案的產品行為並採最小修正，不為此重新引入不必要的架構。只有真正影響產品功能、效能目標或跨 Client 行為的取捨才需要重新決策。

目前實作狀態（Implemented vs Target）：
- **已實作**：Shared Go daemon、ACP v2 WebSocket/stdio、TUI（Bubble Tea v2）、Web UI（React/Vite，可透過 `-tags webui` 內嵌於執行檔）、Headless CLI（`--json` / `--resume`）、Skills（`SKILL.md`）與 MCP（stdio / Streamable HTTP）、輕量級 Go Hooks（`PreTool` / `PostTool` / `TurnEnd` 與內建 `rtk` hook）、Codex 與 Fantasy providers、Queue/Steer/Tree/Fork/Compaction。
- **目標 / 尚未實作**：獨立 Mobile Client、外部 Native Plugin Hook Runtime（見第 9 節與第 13 節）、Web UI 的部分進階指令（`/tree`、`/jumpto`、`/btw`、`/steer`、`/queue`、`/theme`、`/clear`）。

明確不做：第二套 Native Remote API、ACP SDK 依賴、通用 RPC framework、全歷史常駐索引、自動檔案回滾、工具結果專用資料庫、通用資源管理框架、預配置 worker pool、額外 Agent-managed Notes、Code Mode runtime、自建 native plugin hook 生態，以及沒有實際需求的背景工作。保持 Runtime、Context、Protocol 和 UI 都簡單且可驗證。
