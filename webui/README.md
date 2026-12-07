# Really Light Agent Web UI

這是 rla 專案內的 Web UI。它保留原版的 SolidJS 2 UI、session sidebar、對話串流、tool activity、permission、usage 與設定 sheet，但 backend 只適配 `rla`，不啟動或連接 OpenCode/Pi。

## 快速開始

先在專案根目錄安裝 `rla`：

```bash
cd /path/to/really-light-agent
sh scripts/install.sh
```

然後啟動 Web UI：

```bash
cd /path/to/really-light-agent/webui
bun install
bun run dev
```

開啟 <http://127.0.0.1:5173>。

## 設定

| Environment variable | Default | Purpose |
| --- | --- | --- |
| `RLA_BIN` | PATH 裡的 `rla` | 指定已安裝的 rla binary |
| `RLA_WORKDIR` | WebUI 啟動目錄 | rla daemon 的啟動目錄 |
| `RLA_STATE_ROOT` | rla default state | 覆寫 rla 的 session state；未設定時沿用安裝版 rla 的預設 state |
| `ACP_SERVER_PORT` | `8787` | Bun bridge port |
| `VITE_HOST` | `0.0.0.0` | Vite bind address |
| `VITE_ACP_MODE` | bridge | 設成 `mock` 可只跑前端 demo |

Workspace 不固定。新增 session 時輸入任何絕對路徑；session list 會由 rla ACP 回傳全部 workspace 的 session。WebUI 只固定 agent 類型為 `rla`。

## 協議流程

```text
Browser UI
  → Bun AgentBridge (/acp)
  → rla --serve (loopback WebSocket)
  → session / engine / tools / provider
```

瀏覽器仍使用原版 WebUI bridge contract，Bun bridge 內部才使用 rla 的 ACP v2 JSON-RPC。Permission request、session update、cancel、config option 與 reconnect journal 都由 bridge 轉接。

## 驗證

```bash
bun run typecheck
bun run test
bun run build
bun run test:integration
```

## 與一般 ACP 的差異

- 一般 ACP 可連不同 agent；這個版本固定只提供 `rla`。
- 一般 ACP client 通常連既有 daemon；這裡由 Bun bridge 啟動一個獨立的 rla daemon。
- workspace 不固定，session 可跨不同 cwd；但所有 session 都使用 rla runtime。
- 瀏覽器看到的是原版 UI bridge contract，bridge 內部才是 ACP v2 JSON-RPC。
- 不包含 OpenCode/Pi 的 session index、Pi JSONL RPC、agent lease 或 provider-specific compatibility layer。


## 附件

在輸入框旁按「+」選擇文字檔，可選多個並在送出前移除。附件內容會以文字加入 prompt，因此 agent 能直接讀取；請勿附加不想傳給模型的機密。支援 UTF-8 文字檔，最多 10 個、單檔 256 KB、總計 512 KB。支援 PNG、JPEG、GIF、WebP 圖片，圖片合計上限 4 MB，也可從剪貼簿貼上。圖片透過 rla 的專用介面送給模型，是否能分析圖片取決於模型的視覺能力；重新載入歷史紀錄時 rla 不提供圖片資料，因此無法顯示圖片預覽。不支援其他二進位附件；此功能不會上傳檔案至 workspace。
