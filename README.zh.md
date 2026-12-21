# Codex Relay Edge

[English](README.md) · **繁體中文**

**RS 0.2.0 · Orca 0.2.0**

Codex Relay Edge 壓縮電腦與 Codex Proxy RS 之間的請求與串流回應。在 Orca 切換壓縮時，不會中斷正在接收的回覆。如果伺服器已啟用 RS 插件，請直接看[第 2 步](#2-在電腦安裝-orca-插件)。

## 安裝包

請[從原始碼建置](#從原始碼建置)，或到 [Releases](https://github.com/furedericca-lab/codex-relay-edge/releases) 尋找與下表檔名完全相同的安裝包。Orca ZIP 包含桌面面板和[無桌面 CLI](#wsl-與無桌面終端)。WSL 請選用發行版架構對應的 Linux ZIP。

| 安裝位置 | 平台 | 檔名 |
| --- | --- | --- |
| RS 伺服器 | Linux x64 | `codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz` |
| Orca／CLI | Windows x64 | `codex-relay-edge-orca-0.2.0-windows-x64.zip` |
| Orca／CLI | Linux x64 | `codex-relay-edge-orca-0.2.0-linux-x64.zip` |
| Orca／CLI | Linux ARM64 | `codex-relay-edge-orca-0.2.0-linux-arm64.zip` |

請用對應的 `.sha256` 檔案驗證安裝包。以 Linux x64 用戶端為例，在下載資料夾執行 `sha256sum -c codex-relay-edge-orca-0.2.0-linux-x64.zip.sha256`。Windows 請在 PowerShell 執行 `Get-FileHash .\codex-relay-edge-orca-0.2.0-windows-x64.zip -Algorithm SHA256`，再比對雜湊值。

## 1. 在伺服器安裝 RS 插件

需要 Codex Proxy RS **v3.68.0-rc.1 以上**、Linux x64 和 **glibc 2.34 以上**。

1. 在 RS 網頁管理介面開啟 **Plugins（插件）**，選本機上傳。
2. 上傳整個 **`.tar.gz`**，不用解壓。確認預覽名稱是 **Codex Relay Edge**。
3. 將 **`relay-key`** 設成 32–128 字元的隨機金鑰，可用英文字母、數字、連字號和底線。儲存並啟用。
4. 第 2 步會用到同一把配對金鑰。對端網址是 `https://YOUR-RS-HOST/v1/compress`。既有的 RS 模型金鑰與一般模型路由維持不變。

## 2. 在電腦安裝 Orca 插件

請在同一個環境執行 **Orca Desktop v1.4.291 以上**和支援獨立命名設定檔的 Codex CLI。使用 WSL 時，請在同一個發行版內執行 Linux 版 Orca 和 Codex。

1. 將[對應平台的 Orca ZIP](#安裝包) 解壓到固定位置，在 **Settings → Plugins → Development folders…** 加入含有 `orca-plugin.json` 的資料夾，確認權限後啟用。
2. 在右側欄開啟 **Codex Relay Edge → 連線設定**，填入第 1 步的 **RS 對端網址**和**配對金鑰**。若使用自訂的 `CODEX_HOME` 或模型金鑰環境變數，請先在 **Codex 選用設定檔** 填寫，再按 **儲存並啟動**。**模型 API 金鑰**留在 Codex，不要貼到面板。
3. 在啟動環境的 `OPENAI_API_KEY` 或指定的環境變數中提供模型金鑰，執行 `codex --profile codex-relay`。傳送一則短訊息，確認 **最近活動** 出現 **完成**。**測試對端**只驗證配對。

## 3. 設定全局接入（選用）

**只用專用設定檔**：每次執行 `codex --profile codex-relay`，不必修改預設設定。

**照常開啟 Orca / Codex 就使用中繼**：請完成以下步驟。安裝插件或按「壓縮開啟」都不會自動改寫 Codex 設定。

1. 確認「運行中」且第 2 步的請求已完成。建議先[設定 Linux / WSL 或 Windows 自動啟動](orca/README.md#1-start-the-installed-gateway-with-your-user-session)。沒有自動啟動時，每次登入要先按「啟動程序」。
2. 備份 Codex 實際使用的 `config.toml`（預設為 `~/.codex/config.toml`，自訂目錄為 `$CODEX_HOME/config.toml`）。查看頂層的 `model_provider`。例如值為 `"OpenAI"`，就找到既有的 `[model_providers.OpenAI]`。確認它使用同一台 RS 的 Responses API，再修改或補上以下兩行，不要重複新增欄位或更動金鑰：

   ```toml
   base_url = "http://127.0.0.1:8792/v1/compress"
   supports_websockets = false
   ```

   這是 **Codex 的本機入口**，不是面板的 **RS 對端網址**。找不到相符的提供者時，請先使用專用設定檔。
3. 照常開啟新對話。舊對話等回覆結束後重新開啟一次，或執行 `codex resume`。在同一對話切換壓縮，兩種模式各傳一則訊息，確認「運行負載」的「壓縮」與「普通」計數分別增加。

**撤銷全局接入**：先還原上述設定並重新開啟對話，再停止程序。只想關閉壓縮請按「壓縮關閉」；停止程序會讓仍使用本機入口的對話無法連線。

### 切換全局壓縮

壓縮按鈕顯示**下一個動作**，目前模式顯示在「全局壓縮」。綠色「運行中」與紅色「已停止」表示本機程序狀態。兩種模式都會保留本機入口 `http://127.0.0.1:8792/v1/compress`。

| 按鈕 | 下一個請求的傳輸方式 |
| --- | --- |
| **壓縮開啟** | 壓縮後經 HTTPS 傳送至 RS 的 `/v1/compress/…`。 |
| **壓縮關閉** | 改用一般 HTTPS 傳送至同一台 RS 的 `/v1/…`，不傳送配對金鑰。 |

切換適用於**所有已接入這個本機入口的對話**，不會中斷正在接收的回覆。單純安裝插件不會改寫 Codex 預設設定。若要照常啟動 Codex 就能使用按鈕，請先[設定自動啟動與預設入口](orca/README.md#default-routing-and-startup)。原先直接連線的對話只需在設定後重新開啟一次。

本機入口會記住上次選擇的模式。若未設定自動啟動，重新開機後請按 **啟動程序**。若只想取消壓縮，請按 **壓縮關閉**。連按兩次 **停止程序** 會中斷已接入的對話。

### 更換 RS 對端網址或配對金鑰

程序運行時，在 **連線設定** 修改 **RS 對端網址**（只換金鑰則保留原網址），重新輸入 **配對金鑰**，按 **應用並儲存**。只填入可信任的 HTTPS 網址：兩種模式下的新請求都會將模型憑證與對話內容送到該主機。驗證失敗時保留原連線；成功後從下一個請求生效，重啟後仍會沿用。面板不顯示已儲存的金鑰。

| 環境 | 本機明文檔案 |
| --- | --- |
| Linux／WSL | `~/.orca/codex-relay-edge/config.json` |
| Windows | `%USERPROFILE%\.orca\codex-relay-edge\config.json` |

檔案只包含 RS 對端網址（`endpoint`）與配對金鑰（`key`）。請限制檔案存取權限，不要把金鑰放進專案。啟動、還原及移除方式見 [Orca 操作指南](orca/README.md)。

## WSL 與無桌面終端

沒有 Orca Desktop 時，請在執行 Codex 的環境解壓 ZIP。WSL 請選用發行版架構對應的 Linux ZIP。進入 `codex-relay-edge/bin` 後執行：

```sh
./codex-relay-peer run --remote https://YOUR-RS-HOST
```

依提示輸入配對金鑰，畫面不會顯示輸入內容。看到 **Ready** 後，在同一個環境開第二個終端，執行 `codex --profile codex-relay`。在第一個終端按 Ctrl+C 即可停止。此指令不儲存金鑰，也不受 Orca 按鈕控制，請勿與本機入口同時占用相同連接埠。PowerShell 和非互動啟動方式見 [CLI 指南](orca/README.md#headless-cli)。

## 從原始碼建置

**Orca：** 使用 Go 1.25 以上與 Python 3，在專案根目錄執行以下指令。目標可選 `windows-x64`、`linux-x64` 或 `linux-arm64`：

```sh
python3 orca/package.py --target linux-x64
```

以 Linux x64 為例，請解壓 `dist/codex-relay-edge-orca-0.2.0-linux-x64.zip`，再依[第 2 步](#2-在電腦安裝-orca-插件)安裝。

**RS：** 在 Linux x64 安裝 Rust 1.99.1、C 編譯器、Git、Python 3 和 binutils。打包腳本會執行 Rust 測試並驗證安裝包。

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

安裝包與校驗檔會寫到 `dist/`。維護者可以在 `main` 手動執行 [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml)，填入對應 RS 版本的數字 tag（如 `0.2`），或對應 Orca 版本的 tag（如 `orca-0.2.0`）。兩端建置都通過才會發佈，預設為正式版；只想建置、不發佈時，取消勾選 **Publish to GitHub Releases**。

## 中繼功能

- 開啟壓縮後，本機程序會壓縮經 HTTPS 傳往 RS 的請求與回應內容。兩端都有相同的快取前綴時，後續輪次可重用未變更的上下文。
- 中繼將 SSE 逐位元組還原後交給 Codex。回應中斷時，不會產生成功完成事件。
- Orca 面板顯示請求數、最近活動和兩種模式合計的正文節省比例，不含 HTTP 標頭、TLS 和其他網路開銷。

## 實測數據

中繼服務的本機回環測試中，與未壓縮的 SSE 回應相比，混合串流（文字、程式碼、工具呼叫與 PNG）**少 89%**、對話文字 **少 97%**、以 PNG 為主的串流 **少 25%**。這組數字只計回應內容，不含網路開銷。

另一組 **200 ms RTT／30% 丟包**模擬，使用相同的合成輸入：

| 指標 | 直接 HTTP/SSE | 中繼服務 |
| --- | ---: | ---: |
| 每次成功請求的上傳 | 89.2 KiB | 17.0 KiB |
| 每次成功請求的下載 | 110.3 KiB | 23.2 KiB |
| 完成請求數 | 14/20 | 19/20 |
| 最大 SSE 串流間隔（p95） | 5.82 秒 | 11.20 秒 |

流量統計包含封包標頭、丟失封包、重傳和失敗嘗試。以上是中繼服務的歷史實測。
