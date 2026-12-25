# Really Light Agent Web UI

這是 rla ACP daemon 的另一個前端。TUI、Web UI 與其他 ACP client 直接連到同一個 daemon，共用 Session、歷史、工具事件、權限與執行狀態。

## 快速開始

先在另一個 terminal 啟動唯一的 rla daemon：

```bash
cd /path/to/really-light-agent
rla --serve 127.0.0.1:8788
```

`--serve` 接受 `[host:port]` 參數（例如 `rla --serve 127.0.0.1:8788`，或等價的 `--serve=127.0.0.1:8788`）。Web UI 預設連的 endpoint：

```text
ws://127.0.0.1:8788
```

從原始碼執行也可以：

```bash
go run ./cmd/rla --serve 127.0.0.1:8788
```

然後啟動 Web UI：

```bash
cd /path/to/really-light-agent/webui
bun install
bun run dev
```

開啟 <http://127.0.0.1:5173>。

`bun run dev` 啟動 Vite Web UI。瀏覽器直接使用 ACP WebSocket 連到 `ws://127.0.0.1:8788`。

## 設定

| 環境變數 | 預設值 | 用途 |
| --- | --- | --- |
| `VITE_ACP_WS_URL` | `ws://127.0.0.1:8788` | rla ACP daemon WebSocket URL |
| `VITE_HOST` | `0.0.0.0` | Vite 開發伺服器綁定位址 |
| `VITE_PORT` | `5173` | Vite 開發伺服器連接埠 |
| `VITE_ACP_MODE` | native ACP | 設成 `mock` 可只跑前端 demo |

連接其他 daemon：

```bash
VITE_ACP_WS_URL=ws://127.0.0.1:9000 bun run dev
```

## 協議流程

```text
TUI / Browser UI / other ACP client
              │
       ACP v2 JSON-RPC
              │
      rla --serve daemon 127.0.0.1:8788
              │
   session / engine / tools / provider
```

Web UI 沒有第二套 bridge protocol，也不啟動或停止 rla daemon。關閉 Web UI 不會影響 daemon 或其他前端。`jumpto` 等純 viewport 行為由 Web UI 自己管理，不改變 active branch 或模型 context。

## 驗證

```bash
bun run typecheck
bun test
bun run build
```

`bun test` 會執行單元測試（不需啟動 daemon 或瀏覽器）。Browser smoke test（`bun run test:browser`）與 integration test（`bun run test:integration`）則需要先啟動 daemon：

```bash
rla --serve 127.0.0.1:8788
bun run test:integration
```

也可以指定其他 endpoint：

```bash
VITE_ACP_WS_URL=ws://127.0.0.1:9000 bun run test:integration
```

## 附件

在輸入框旁按「+」選擇文字檔，可選多個並在送出前移除。附件內容會以文字加入 prompt，因此 agent 能直接讀取；請勿附加不想傳給模型的機密。支援 UTF-8 文字檔，最多 10 個、單檔 256 KB、總計 512 KB。支援 PNG、JPEG、GIF、WebP 圖片，圖片合計上限 4 MB，也可從剪貼簿貼上。圖片透過 rla 的專用介面送給模型，是否能分析圖片取決於模型的視覺能力；重新載入歷史紀錄時 rla 不提供圖片資料，因此無法顯示圖片預覽。不支援其他二進位附件；此功能不會上傳檔案至 workspace。
