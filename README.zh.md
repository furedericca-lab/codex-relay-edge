# Codex Relay Edge

[English](README.md) · **繁體中文**

**RS 0.2.2 · Orca 0.2.2** · 原始碼版本

Codex Relay Edge 壓縮電腦與 Codex Proxy RS 之間的請求與串流回應。在 Orca 切換壓縮時，不會中斷正在接收的回覆。如果伺服器已啟用 RS 插件，請直接看[第 2 步](#2-在電腦安裝-orca-插件)。

## 安裝包

**下載 [RS 與 Orca 0.2.0](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.2.0)。** 安裝下列套件請看 [0.2.0 說明](https://github.com/furedericca-lab/codex-relay-edge/blob/orca-0.2.0/README.zh.md)。本頁的內層加密需要兩端都是 0.2.2，可先[從原始碼建置](#從原始碼建置)。WSL 請選發行版架構對應的 Linux ZIP。

| 安裝位置 | 平台 | 檔名 |
| --- | --- | --- |
| RS 伺服器 | Linux x64 | [codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz) |
| Orca／CLI | Windows x64 | [codex-relay-edge-orca-0.2.0-windows-x64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-orca-0.2.0-windows-x64.zip) |
| Orca／CLI | Linux x64 | [codex-relay-edge-orca-0.2.0-linux-x64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-orca-0.2.0-linux-x64.zip) |
| Orca／CLI | Linux ARM64 | [codex-relay-edge-orca-0.2.0-linux-arm64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-orca-0.2.0-linux-arm64.zip) |

從同一個 Release 下載對應的 `.sha256`。以已發行的 Linux x64 用戶端為例，執行 `sha256sum -c codex-relay-edge-orca-0.2.0-linux-x64.zip.sha256`；Windows 則執行 `Get-FileHash .\codex-relay-edge-orca-0.2.0-windows-x64.zip -Algorithm SHA256` 後比對雜湊。自行建置請使用該次建置產生的校驗檔。

## 1. 在伺服器安裝 RS 插件

以下步驟適用於自行建置的 0.2.2。

需要 Codex Proxy RS **v3.68.0-rc.1 以上**、Linux x64 和 **glibc 2.34 以上**。

1. 在 RS 網頁管理介面開啟 **Plugins（插件）**，選本機上傳。
2. 上傳整個 **`.tar.gz`**，不用解壓。確認預覽名稱是 **Codex Relay Edge**。
3. 將 **`relay-key`** 設成 32–128 字元的隨機金鑰，可用英文字母、數字、連字號和底線。儲存並啟用。
4. 第 2 步會用到同一把配對金鑰。對端網址是 `https://YOUR-RS-HOST/v1/compress`。既有的 RS 模型金鑰與一般模型路由維持不變。

### 選用：在 HTTPS 內再加密

RS 只有一個內層傳輸選單，預設「關閉」。關閉只停用內層加密，仍走 zstd-r1 壓縮與 HTTPS；開啟「標準」或「前向保密」會在壓縮後加密。資料面的 TLS 終結點仍可看到外層端點、流量長度及時間；對話、模型憑證與快取 ID 位於內層。

| RS 檔位 | 完成可信配對後的資料傳輸 |
| --- | --- |
| 關閉 `off` | 原壓縮協定，無內層加密。舊客戶端維持原網址與金鑰。 |
| 標準 `standard` | RFC 9180 HPKE：X25519、HKDF-SHA256、ChaCha20-Poly1305。已有公鑰時首請求不多等一個握手往返。舊私鑰外洩後無法補救已錄下的流量。 |
| 前向保密 `forward-secret` | `Noise_NNpsk0_25519_ChaChaPoly_SHA256`，使用獨立配對祕密與每次會話的臨時金鑰。冷連線多一個往返，熱會話可重用，不送早期應用資料。 |

**每個 RS 設定一次獨立配對入口。** 若對話網址為 `https://HOST/v1/compress`，將 DNS-only 的 `relay-pair.HOST:9443` 直指 RS。為它配置獨立的公開受信 TLS 憑證；唯一 DNS SAN 必須是該完整主機名，私鑰不交給 CDN。在 RS 設定 `inner-public-endpoint`、`pair-origin-listen`、`pair-origin-cert`、`pair-origin-key`（PEM 絕對路徑，私鑰權限 `0600`）。Orca 不信任本機新增根憑證、萬用憑證或轉址，首次成功後也會固定公開身分。首次配對仍取決於該獨立域名與公信憑證的控制權。

`pair-origin-trusted-bearer` 是部署者確認原授權憑證尚未暴露，與選檔分開。若 bearer 曾經不可信 TLS 中轉，須先換新；關閉內層、走舊協定後它也可能再次暴露，不可再拿已暴露的憑證做新配對。前向保密需在 RS 設一次獨立 `inner-key`，可由插件二進位的 `--generate-inner-key` 產生；不拿 bearer 當加密金鑰。每個獨立 RS／授權群組使用自己的金鑰。

Orca 可沿用最多 40 秒的受信加密政策，並在到期前更新。快取的「關閉」只供顯示：每次要送出沒有內層加密的 zstd/HTTPS 請求，或「停用壓縮」走直連時，gateway 都會在準備完本機請求後再向已釘選的獨立入口確認。這會多一次控制請求。已釘選的查詢可以重用短效 HTTPS 連線，必要時重新建立並驗證；即使重用連線，也必須收到最新、不可快取的政策。控制請求不含對話或認證金鑰；無法驗證時在本機擋下。快取未命中且尚未呼叫模型的重送，也會重新確認。

已移轉的舊設定在沒有配對 DNS 記錄時可繼續使用，顯示「未驗證的舊版連線」。全新安裝連已知舊版 RS 時，須先明確確認一次。這個例外綁定原網址與認證金鑰，不能覆蓋已記錄的身分、TLS 驗證失敗或已驗證的加密政策。請勿透過未驗證的路徑傳送機密內容。

RS 設定切換不能收回切換前已獲准並送出的請求。計畫切換時，先確認客戶端讀到新的加密政策再繼續傳送敏感資料。舊客戶端會在強制加密的中轉入口被拒絕，但請求可能已送到資料面的 TLS 終結端。此插件不管理 gateway 以外的普通 `/v1/*` 請求。Orca 第二行顯示上次觀察到的演算法，RS 顯示目前設定與上次通過驗證的請求。

反向代理須保留 `/v1/compress/.inner/` 的 `X-Cre-Session` 與 `X-Cre-Frame` 請求標頭，請勿記錄兩者。後者至多 384 個 Base64URL 字元，只承載已認證的密文；大訊息仍走 HTTP 正文。無法辨識的封包不會改送明文或重試執行狀態不明的模型操作。

請把 `inner-state-dir` 放在持久本機磁碟，整體備份及還原私鑰、公開身分標記及 SQLite 防重放紀錄。狀態不一致時拒絕。防重放涵蓋同一實例的程序重啟，不支援多個獨立實例各自受理同一配對。下方數據為歷史壓縮數據。

## 2. 在電腦安裝 Orca 插件

請在同一個環境執行 **Orca Desktop v1.4.291 以上**和支援獨立命名設定檔的 Codex CLI。使用 WSL 時，請在同一個發行版內執行 Linux 版 Orca 和 Codex。

1. 將[建置好的 0.2.2 Orca ZIP](#從原始碼建置) 解壓到固定位置，在 **Settings → Plugins → Development folders…** 加入含有 `orca-plugin.json` 的資料夾，確認權限後啟用。
2. 在右側欄開啟 **Codex Relay Edge → 連線設定**，填入第 1 步的 **RS 對端網址**和**配對金鑰**。若使用自訂的 `CODEX_HOME` 或模型金鑰環境變數，請先在 **Codex 選用設定檔** 填寫，再按 **儲存並啟動**。**模型 API 金鑰**留在 Codex，不要貼到面板。
3. 若 RS 已確認要求加密，在本機按一次 **啟用加密連線**。若 RS 關閉加密，不需啟用。
4. 在啟動環境的 `OPENAI_API_KEY` 或指定的環境變數中提供模型金鑰，執行 `codex --profile codex-relay`。傳送一則短訊息，確認 **最近活動** 出現 **完成**。**測試對端**只驗證配對。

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
3. 照常開啟新對話。舊對話等回覆結束後重新開啟一次，或執行 `codex resume`。RS 關閉內層加密時，可在同一對話切換壓縮，確認「壓縮」和「普通」計數分別增加；RS 要求加密時，則確認串流完成且顯示實際加密狀態。

**撤銷全局接入**：先還原上述設定並重新開啟對話，再停止程序。只想關閉壓縮請按「壓縮關閉」；停止程序會讓仍使用本機入口的對話無法連線。

### 切換全局壓縮

壓縮按鈕顯示**下一個動作**，目前模式顯示在「全局壓縮」。綠色「運行中」與紅色「已停止」表示本機程序狀態。RS 要求加密的政策優先；原先儲存的直連偏好不會繞過加密。兩種模式都會保留本機入口 `http://127.0.0.1:8792/v1/compress`。

| 按鈕 | 下一個請求的傳輸方式 |
| --- | --- |
| **壓縮開啟** | 壓縮後經 HTTPS 傳送至 RS 的 `/v1/compress/…`。 |
| **壓縮關閉** | RS 關閉加密或明確使用舊版相容連線時，改用一般 HTTPS 至 `/v1/…`，不送中繼認證金鑰。RS 要求加密時不能切到直連。 |

切換適用於**所有已接入這個本機入口的對話**，不會中斷正在接收的回覆。單純安裝插件不會改寫 Codex 預設設定。若要照常啟動 Codex 就能使用按鈕，請先[設定自動啟動與預設入口](orca/README.md#default-routing-and-startup)。原先直接連線的對話只需在設定後重新開啟一次。

本機入口會記住上次選擇的模式。若未設定自動啟動，重新開機後請按 **啟動程序**。若只想取消壓縮，請按 **壓縮關閉**。連按兩次 **停止程序** 會中斷已接入的對話。

### 更換 RS 對端網址或配對金鑰

程序運行時，在 **連線設定** 修改 **RS 對端網址**（只換金鑰則保留原網址），重新輸入 **配對金鑰**，按 **應用並儲存**。只填入可信任的 HTTPS 網址：兩種模式下的新請求都會將模型憑證與對話內容送到該主機。驗證失敗時保留原連線；成功後從下一個請求生效，重啟後仍會沿用。面板不顯示已儲存的金鑰。

| 環境 | 本機明文檔案 |
| --- | --- |
| Linux／WSL | `~/.orca/codex-relay-edge/config.json` |
| Windows | `%USERPROFILE%\.orca\codex-relay-edge\config.json` |

檔案只包含 RS 對端網址（`endpoint`）與中繼認證金鑰（`key`）。可信配對狀態另外儲存，前向保密的配對憑證只存系統鑰匙圈。請限制檔案存取權限，不要把金鑰放進專案。啟動、還原及移除方式見 [Orca 操作指南](orca/README.md)。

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

以 Linux x64 為例，請解壓 `dist/codex-relay-edge-orca-0.2.2-linux-x64.zip`，再依[第 2 步](#2-在電腦安裝-orca-插件)安裝。

**RS：** 在 Linux x64 安裝 Rust 1.99.1、C 編譯器、Git、Python 3 和 binutils。打包腳本會執行 Rust 測試並驗證安裝包。

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

安裝包與校驗檔會寫到 `dist/`。維護者可以在 `main` 手動執行 [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml)，填入對應 RS 版本的數字 tag（如 `0.2.2`），或對應 Orca 版本的 tag（如 `orca-0.2.2`）。兩端建置都通過才會發佈，預設為正式版；只想建置、不發佈時，取消勾選 **Publish to GitHub Releases**。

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

另以 0.2.2 模擬弱網 B，每檔 20 次，標準與關閉都完成 19 次，標準流量較少；但同一案例兩次在首字後停約 1.43 秒，關閉約 40 ms。前向保密的新會話多一次往返，重用已建會話時不需重做握手。

開發驗證：`scripts/verify-inner.sh quick` 執行單元與介面測試；`artifact`、`stock`、`warm`、`policy`、`weaknet` 分別覆蓋封裝相容性、官方主機、熱連線、持續政策流量及弱網效能。依指令提示提供本機測試素材，不需正式服務憑據。
