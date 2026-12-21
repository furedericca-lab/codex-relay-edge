# Orca 本機中繼安裝指南

適用於 Codex Relay Edge **Orca 0.1.0 候選版**。Orca 負責設定與起停，本機中繼透過 HTTPS 連到已啟用 Codex Relay Edge 的 Codex Proxy RS。原本的 Codex 啟動方式與預設設定不變。

## 安裝前

- 桌面版 Orca **v1.4.291 以上**，以及支援獨立命名設定檔的 Codex CLI。
- 選對候選 ZIP：Windows 用 `windows-x64`；原生 Linux 用 `linux-x64` 或 `linux-arm64`。Linux 請先登入桌面並解鎖系統鑰匙圈。WSL、SSH 工作區和 macOS 不在此版範圍。
- RS 端須先啟用相容的壓縮中繼插件（已驗證 RS `v3.68.0-rc.1` 搭配 RS 插件 `0.2.0`）。準備對端 HTTPS 網址、配對金鑰和既有模型 API 金鑰。**配對金鑰只填 Orca，模型金鑰只放在 Codex 啟動環境。**

## 安裝並連線

1. 在本機解壓候選 ZIP，保留解壓出的 `codex-relay-edge` 資料夾。這個 ZIP 不用上傳到 RS。
2. 在 Orca 開啟 **Settings → Plugins → Development folders…**，新增含 `orca-plugin.json` 的 `codex-relay-edge` 資料夾。檢查授權並啟用後，從右側欄開啟 **Codex Relay Edge**。
3. 在 **RS 對端網址**輸入 `https://YOUR-RS-HOST/v1/compress`，填入 RS 插件設定的**配對金鑰**。展開 **Codex 選用設定檔**，確認模型金鑰的環境變數名稱（預設 `OPENAI_API_KEY`），並在啟動 Codex 的環境中提供該變數。如果原本用自訂 `CODEX_HOME`，在首次安裝時填入同一個原生絕對路徑；否則留空。
4. 按 **安裝並連線**，再按 **測試對端**。面板應顯示本機**運行中**及對端**配對成功**。這只確認配對，模型金鑰仍需用下一步驗證。
5. 在 Orca 選中本機工作區後按 **用中繼開 Codex**，或從本機 PowerShell／Linux 終端執行：

   ```sh
   codex --profile codex-relay
   ```

   送一則短訊息，確認有串流回覆，且 Orca 的 **最近活動**出現「收到請求」「首段文字」「完成」。只使用這個選用設定檔的 Codex 會經過本機中繼。

## 驗證關閉 Orca 後仍能使用

1. 記下 **本機程序**旁的識別碼，完全退出 Orca（只關側欄不算）。
2. 在 Orca 以外的原生終端再跑一次 `codex --profile codex-relay`，送一個新請求並確認有串流。
3. 重開 Orca，核對程序識別碼未變且活動紀錄有剛才的請求。按 **停止**後再重開 Orca，確認仍顯示**已停止**。需要時按 **啟動**；重開機後也需手動啟動。

候選版已驗證安裝包格式及 Codex CLI 經 RS 的串流相容性；Windows／Linux 桌面起停與金鑰儲存仍以實機結果為準。

## 常見問題與移除

- **配對金鑰遭拒**：核對 RS 端金鑰。換金鑰後按 **儲存／更換金鑰 → 套用配置**；「已存」與「運行」版本應一致。
- **配對成功但模型請求失敗**：確認啟動 Codex 的環境有設定正確的模型金鑰變數，並核對 RS 模型權限。若從外部終端可用、Orca 內不行，檢查 Orca 終端是否有同一個變數。
- **8792 已被占用**：先辨認佔用它的程序，再使用該程序自己的停止方式。排除衝突前，不要用選用設定檔發送請求。
- **找不到選用設定檔**：確認用的是本機 Codex CLI，且其 `CODEX_HOME` 與安裝時一致。若已有同名檔案，插件不會覆寫。
- **移除**：在面板按 **停止並移除本機設定**，再按一次確認，最後才從 Orca 移除 development folder。若有手動修改過選用設定檔，插件會保留它。
