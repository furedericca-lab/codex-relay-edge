# Codex Relay Edge

[English](README.md) · **繁體中文**

壓縮你的電腦與 Codex Proxy RS 伺服器之間的 Codex 流量。**伺服器裝 RS 插件，電腦裝 Orca 插件。** 如果伺服器已經啟用 RS 插件，直接跳到[第 2 步](#2-在電腦安裝-orca-插件)。在 WSL 或未安裝 Orca Desktop 的終端，請改用[同環境 CLI](https://github.com/furedericca-lab/codex-relay-edge/blob/main/orca/README.md#headless-cli)。下方 Orca 0.1.1 ZIP 已包含 `run` 指令。

## 下載

到 [Release Orca 0.1.1](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.1.1) 下載對應的安裝包。RS 插件版本是 **0.2.0**，Orca 插件版本是 **0.1.1**。如果 RS 已經在跑 0.2.0，只需下載 Orca ZIP。

| 安裝位置 | 平台 | 安裝包 | 校驗檔 |
| --- | --- | --- | --- |
| RS 伺服器 | Linux x64 | [下載 TAR.GZ](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz.sha256) |
| Orca／中繼 CLI | Windows x64 | [下載 ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-windows-x64.zip) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-windows-x64.zip.sha256) |
| Orca／中繼 CLI | Linux x64 | [下載 ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-x64.zip) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-x64.zip.sha256) |
| Orca／中繼 CLI | Linux ARM64 | [下載 ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-arm64.zip) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-arm64.zip.sha256) |

請下載 **Assets** 裡上面列出的安裝包。GitHub 自動附上的 **Source code** 壓縮檔不含可安裝的插件。

- **Linux**：把安裝包和校驗檔放在同一資料夾。RS 用 `sha256sum -c codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz.sha256` 驗證；Orca 請換成對應 ZIP 的 `.sha256` 檔名。
- **Windows**：在 PowerShell 執行 `Get-FileHash .\codex-relay-edge-orca-0.1.1-windows-x64.zip -Algorithm SHA256`，把輸出的雜湊和對應校驗檔比對。

## 中繼功能

- 本機中繼會壓縮經 HTTPS 傳往 RS 的請求與回應內容。兩端都有相同的快取前綴時，後續輪次可重用未變更的上下文。
- 中繼將 SSE 逐位元組還原後交給 Codex。回應中斷時，不會產生成功完成事件。
- Orca 面板可查看在途請求、串流與最近活動。中繼使用 `/v1/compress`，RS 的一般路由維持不變。

## 實測數據

中轉服務 的本機回環測試中，與未壓縮的 SSE 回應相比，混合串流（文字、程式碼、工具呼叫與 PNG）**少 89%**、對話文字 **少 97%**、以 PNG 為主的串流 **少 25%**。這組數字只計回應內容，不含網路開銷。

另一組 **200 ms RTT／30% 丟包**模擬，使用相同的合成輸入：

| 指標 | 直接 HTTP/SSE | 中轉服務 |
| --- | ---: | ---: |
| 每次成功請求的上傳 | 89.2 KiB | 17.0 KiB |
| 每次成功請求的下載 | 110.3 KiB | 23.2 KiB |
| 完成請求數 | 14/20 | 19/20 |
| 最大 SSE 串流間隔（p95） | 5.82 秒 | 11.20 秒 |

流量統計包含封包標頭、丟失封包、重傳和失敗嘗試。以上是 中轉服務 的歷史實測。

## 1. 在伺服器安裝 RS 插件

需要 Linux x64、**glibc 2.34 以上**，以及 Codex Proxy RS **v3.68.0-rc.1 或之後相容的穩定版**。升級 RS 前先驗證相容性；如果出現相容性警告，不要強制安裝。

1. 在 RS 網頁管理介面開啟 **Plugins（插件）**，選本機上傳。
2. 上傳整個 **`.tar.gz`**，不用解壓。確認預覽名稱是 **Codex Relay Edge**。
3. 將 **`relay-key`** 設成 32–128 字元的隨機金鑰，可用英文字母、數字、連字號和底線。儲存並啟用。若是升級，請在**原有插件實例**切換版本，保留金鑰和設定。
4. 第 2 步會用到同一把配對金鑰。對端網址是 `https://YOUR-RS-HOST/v1/compress`。既有的 RS 模型金鑰與一般模型路由維持不變。

## 2. 在電腦安裝 Orca 插件

需要 **Orca Desktop v1.4.291 以上**，以及支援獨立命名設定檔的原生 Codex CLI。Linux 請先登入桌面並解鎖系統鑰匙圈。桌面面板僅管理原生本機工作區。WSL 請在同一個發行版內啟動 Linux 中繼和 Codex，無須透過 Windows Orca。macOS 不在支援平台之列。

1. 解壓符合平台的 ZIP，把 **`codex-relay-edge`** 資料夾放在固定位置。到 Orca 的 **Settings → Plugins → Development folders…**，加入含有 `orca-plugin.json` 的這個資料夾，再啟用插件。
2. 在右側欄開啟 **Codex Relay Edge**，輸入 RS 的 HTTPS 對端網址及同一把**配對金鑰**。如果你用的是自訂模型金鑰環境變數或自訂 `CODEX_HOME`，首次安裝前先展開 **Codex 選用設定檔**，填入變數名稱或設定目錄的絕對路徑。
3. **模型 API 金鑰**留在啟動 Codex 的環境中（預設是 `OPENAI_API_KEY`），不要貼到面板。按 **安裝並連線**，再按 **測試對端**。
4. 在原生本機工作區按 **用中繼開 Codex**，或在本機終端執行：

   ```sh
   codex --profile codex-relay
   ```

5. 發一則短訊息，確認文字持續串流，面板的 **最近活動**也出現新請求及完成紀錄。**測試對端**只驗證配對；一般方式啟動的 Codex 仍使用原本設定。

**起停：**在面板按 **停止**關閉中繼，按 **啟動**恢復。電腦重開機後，需要從 Orca 再啟動。此預覽版設計上會在 Orca 退出後繼續運行；請完全退出 Orca，再從外部終端用 `codex --profile codex-relay` 發一個新請求，驗證自己電腦上的行為。若 `8792` 已被佔用，先排除衝突再透過這個設定檔發送請求。

**移除：**在面板按兩次 **停止並移除本機設定**確認，再到 **Settings → Plugins** 移除開發資料夾。要停用伺服器端，則在 RS 管理介面停用插件。

## WSL 與無桌面終端

下載上方對應架構的 0.1.1 ZIP。WSL 請選發行版架構對應的 Linux ZIP，不用 Windows ZIP。在 Codex 所在的同一個環境解壓，進入 `codex-relay-edge/bin`，執行 `./codex-relay-peer run --remote https://YOUR-RS-HOST`。如果解壓後沒有執行權限，先執行 `chmod u+x codex-relay-peer`。按提示輸入配對金鑰（不會回顯或存檔）。看到 **Ready** 後，在同一個系統或 WSL 發行版開第二個終端，沿用模型 API 金鑰，執行 `codex --profile codex-relay`。在第一個終端按 Ctrl+C 即可停止。不需變更 WSL 網路模式或系統代理；PowerShell、非互動啟動及移除見 [CLI 指南](https://github.com/furedericca-lab/codex-relay-edge/blob/main/orca/README.md#headless-cli)。

## 從原始碼構建（選用）

**RS：**在 Linux x64 安裝 Rust 1.99.1、C 編譯器、Git、Python 3 和 binutils。打包腳本會執行 Rust 測試並驗證產物的 glibc 相容性。

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

**Orca：**使用 Go 1.25 以上與 Python 3。目標可選 `windows-x64`、`linux-x64` 或 `linux-arm64`：

```sh
python3 orca/package.py --target linux-x64
```

安裝包與校驗檔會寫到 `dist/`。維護者可以在 `main` 手動執行 [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml)，填入對應 RS 版本的數字 tag（如 `0.2`），或對應 Orca 版本的 tag（如 `orca-0.1.1`）。兩端構建都通過才會發佈，預設為正式版；只想構建、不發佈時，取消勾選 **Publish to GitHub Releases**。
