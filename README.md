# TwitCasting FCM Receiver

> 專案說明：自架式 TwitCasting Web Push 接收器，解密通知並輸出至標準輸出或自訂 Webhook。
>
> 作者／維護者：[@jieri222](https://github.com/jieri222)
>
> 專案網址：<https://github.com/jieri222/twitcasting-fcm-receiver>

接收 TwitCasting Web Push 通知，解密後輸出到標準輸出；也可以選擇轉送到自訂 Webhook。

本專案為非官方工具，與 TwitCasting／Moi、Google 或 Mozilla 無隸屬或背書關係。

## 功能

- 預設連線至 Mozilla Autopush WebSocket；也可選擇直接連線至 Google MCS，接收 Web Push 通知。
- 使用本機保存的金鑰解密通知。
- 將解密內容輸出到標準輸出，或選擇轉送至 `WEBHOOK_URL`。
- 使用 Firebase Installations 與 FCM 註冊推播 token，並可回報給 TwitCasting。
- 使用 `--list-subs` 列出目前帳號的訂閱頻道。
- 使用 `--subscribe` 新增頻道訂閱，或以 `--unsubscribe` 移除訂閱。

## 需求

- Go 1.26.2 或更新版本。
- 要使用 FCM 註冊功能，需設定 Firebase 專案參數。
- 要列出訂閱或向 TwitCasting 回報 FCM token，需提供有效的登入 Cookie。

## 設定

複製 `.env.example` 為 `.env`，填入需要的值：

| 變數 | 必要性 | 說明 |
| --- | --- | --- |
| `FCM_API_KEY` | FCM 註冊必要 | Firebase 專案 API key。 |
| `FCM_PROJECT_ID` | FCM 註冊必要 | Firebase 專案 ID。範本預設為 `twitcasting-web-push`。 |
| `FCM_APP_ID` | FCM 註冊必要 | Firebase Web App ID。 |
| `TC_COOKIE` | 選用 | TwitCasting 登入 Cookie；至少需包含 `tc_id` 與 `tc_ss`。需要回報 FCM token 或管理訂閱時使用。請勿分享或提交。 |
| `TC_CSRF_TOKEN` | 選用 | 覆寫 CSRF token；預設使用 `TC_COOKIE` 讀取 `notifyindex.php`，從 `tc-page-variables` 的 `csrf_token` 自動取得，僅附加到 `/push/register/fcm`。 |
| `TC_DEVICE_ID` | 選用 | 覆寫回報 FCM token 時使用的 device ID；未設定時從 `TC_COOKIE` 的 `web_devid` 讀取。訂閱管理會直接使用 Cookie 中的 `web_devid`。 |
| `PUSH_BACKEND` | 選用 | `mozilla`（預設）或 `google`。 |
| `GOOGLE_STATE_FILE` | 選用 | Google 後端的獨立狀態檔，預設為 `${STATE_FILE}.google.json`。不可與 Mozilla 的 `STATE_FILE` 相同。 |
| `PUSH_URL` | 選用 | 僅 Mozilla 後端使用的 Autopush WebSocket URL；預設為 `wss://push.services.mozilla.com/`。 |
| `STATE_FILE` | 選用 | 狀態檔路徑；預設為目前目錄的 `state.json`。 |
| `VAPID_KEY` | 選用 | 傳給 Push WebSocket 註冊訊息的 VAPID 公鑰。 |
| `FCM_VAPID_KEY` | 選用 | 傳給 Firebase FCM 註冊請求的 VAPID 公鑰。 |
| `WEBHOOK_URL` | 選用 | 通知解密並保存至本機佇列後，以 `application/octet-stream` POST 到此網址。 |
| `WEBHOOK_QUEUE_DIR` | 選用 | Webhook 持久化佇列目錄。Mozilla 預設為 `${STATE_FILE}.outbox`，Google 為 `${GOOGLE_STATE_FILE}.outbox`。 |

FCM 註冊參數未設定完整時，程式仍可嘗試接收 Web Push，但會略過 FCM 註冊。

### 使用 Cookie 的影響與風險

`TC_COOKIE` 是登入憑證，不是一般設定值。程式會把它附加在 TwitCasting 網站或前端 API 的請求上；持有有效 Cookie 的程式或人員，可能在 Cookie 權限範圍內代表你使用帳號。Cookie 的實際權限、有效期限，以及 TwitCasting 是否會因這類非官方自動化請求要求重新登入或採取其他安全措施，都無法由本專案確認。

請只使用自己的帳號 Cookie，不要使用他人帳號或把 Cookie 貼到 issue、聊天訊息、截圖或日誌。建議在專用環境執行，限制 `.env` 和執行環境的存取權；若懷疑 Cookie 外洩，請登出或撤銷相關登入工作階段。即使不設定 `TC_COOKIE`，程式仍可能使用已保存的 `state.json` 和 FCM 設定接收推播。

程式預設從 `TC_COOKIE` 內沿用網站提供的 `web_devid`。`TC_DEVICE_ID` 只會覆寫回報 FCM token 時送出的 device ID；訂閱管理仍直接使用 Cookie 中的 `web_devid`。目前沒有讓程式自行產生 ID：網站端如何驗證或關聯 `web_devid` 沒有公開說明，自行產生可能被視為另一台裝置、建立額外註冊，或被端點拒絕。建議先沿用 Cookie 中的值，也不要設定與 Cookie 不同的 `TC_DEVICE_ID`，除非已確認服務端接受這種組合。

## 執行

啟動通知接收器：

```sh
go run .
```

使用 Google 直連後端（沿用既有 Firebase 參數與 TwitCasting Cookie）：

```sh
PUSH_BACKEND=google GOOGLE_STATE_FILE=state.google.json go run .
```

Google 後端會先透過 HTTPS 執行裝置 check-in 與 register3，使用本專案既有的 Firebase Installation／FCM 註冊流程建立新 token，再以 TLS 連線至 `mtalk.google.com:5228`，不經過 Mozilla。需完整設定 `FCM_API_KEY`、`FCM_PROJECT_ID` 與 `FCM_APP_ID`；`FCM_VAPID_KEY` 僅在網站使用自訂 VAPID key 時設定。Google 後端不使用 `PUSH_URL` 或 Mozilla 的 `VAPID_KEY`。

Google 狀態檔保存裝置 ID、security token、解密金鑰、FCM／網站綁定資訊與最多 256 個近期通知 ID，檔案權限為 `0600`。它與 Mozilla 狀態分開保存，不會移轉舊 Mozilla token。切換後端並啟動程式時會重新向 TwitCasting 回報 token；請勿使用同一個網站 device ID 同時啟動兩個後端，以免註冊互相覆蓋。要回到預設後端：

```sh
PUSH_BACKEND=mozilla go run .
```

MCS 握手逾時為 30 秒，閒置一分鐘會發送心跳，15 秒未收到回應會重連。通知完成解密與本機交付／Webhook 落盤、並保存 persistent ID 後才 ACK；握手、讀寫與背景工作都會隨 SIGINT／SIGTERM 結束。網站註冊失敗會在背景重試。Google 的裝置驗證被拒時會於下次連線重建裝置；暫時的 check-in 故障會保留原有憑證。

Google MCS 是非官方接收端實作。已使用範本的公開 Firebase 參數實測 Google check-in、FCM 註冊與 MCS 握手；以同一狀態重啟後，裝置、私鑰與 FCM token 均能沿用。這些連線測試未帶 TwitCasting Cookie、未回報網站 token，真實 TwitCasting 通知仍需另行驗證。可先觀察 `Google MCS transport ready`、`FCM registration refreshed` 與 `site registration completed`，再確認 `Google notification decrypted`；僅出現傳輸就緒不足以證明網站綁定與通知送達。

列出登入帳號的訂閱頻道：

```sh
go run . --list-subs
```

可一次加入或移除多個 TwitCasting 頻道，參數可重複指定或用逗號分隔（需設定 `TC_COOKIE`）：

```sh
go run . --subscribe alice --subscribe bob
go run . --subscribe alice,bob
go run . --unsubscribe alice,bob
```

一次只能執行一種訂閱管理命令（列出、加入或移除）；批次操作會逐一處理所有頻道，若有失敗會在完成其他項目後回報錯誤。`TC_COOKIE` 至少要包含登入 Cookie `tc_id` 與 `tc_ss`；新增或移除訂閱也必須包含 `web_devid`。

顯示除錯日誌：

```sh
go run . --verbose
```

建立執行檔：

```sh
go build .
```

## 輸出與 Webhook

每則成功解密的通知會輸出到標準輸出。若設定 `WEBHOOK_URL`，程式先將通知明文寫入持久化佇列並同步至磁碟，才向推播服務 ACK；寫入失敗會中斷 session 並留下通知供服務端重送。單一背景 worker 負責 HTTP POST，每次逾時為 15 秒，非 2xx 或連線失敗會以指數退避重試（2 秒起，最多 256 秒），待送項目會在重連或程式重啟後繼續處理。

交付採至少一次語意：接收端已處理但回應遺失，或程式在保存成功紀錄前中斷，都可能重送。每次請求都有固定的 `Idempotency-Key`，接收端應依此去重。成功後會移除佇列內的明文，保留七天的去重紀錄；此期間同一推播重送也不會重複輸出 stdout。未啟用 Webhook 時，stdout 不提供持久化或去重保證。

佇列檔含有明文與原始目的 URL，請保護並持久化整個佇列目錄。新建目錄權限為 `0700`，檔案為 `0600`。變更 `WEBHOOK_URL` 後，先前待送項目仍會送往原目的地；取消 `WEBHOOK_URL` 會暫停佇列處理。每一組 state／佇列僅供單一程式實例使用。請只設定自己信任且使用 TLS 的接收端點。

## 註冊恢復與診斷

- 首次啟動、舊狀態檔缺少更新資訊、Firebase／Web Push 註冊參數變更，會重新註冊 FCM；既有註冊每七天嘗試更新一次。七天是檢查週期，不代表 token 固定七天過期。更新使用 Firebase SDK 的 [PATCH 註冊流程](https://github.com/firebase/firebase-js-sdk/blob/main/packages/messaging/src/internals/requests.ts)，404 時改為建立註冊。
- Firebase Installation refresh 回傳 401／404 時會重建 Installation。暫時失敗會保留原 FCM token，背景每分鐘重試，接收連線會繼續運作。
- TwitCasting 綁定會記錄 token、`tc_id` 與 device ID；更換帳號或裝置後會重新回報；程式啟動時也會重新綁定，讓後端切換生效。既有狀態檔缺少這些資訊時也會重新回報。Cookie、device ID 在啟動時從環境讀取；更新 `.env` 後需重啟。
- 狀態檔內容會在啟動時驗證。錯誤的私鑰、auth、channel ID 或不完整 Installation 會明確失敗，程式不會自行刪除或覆寫損壞的憑證。
- INFO 日誌分別顯示推播傳輸就緒、FCM 更新成功、網站綁定成功、通知解密及 Webhook 送達。傳輸就緒只代表推播連線與 channel 可用；仍須確認後續註冊與實際通知。
- `--list-subs` 會拒絕登入跳轉與不完整回應。若頁面沒有可識別的頻道項目，目前會回報無法確認，避免將登入失效或頁面變動誤報成零訂閱；真正的空清單也會得到此訊息，待有登入後的空清單樣本才能可靠區分。

## 驗證

```sh
go test -race ./...
go vet ./...
go build ./...
```

測試包含本機 HTTP／WebSocket／MCS 伺服器、Google check-in/register3、MCS 心跳與握手取消、persistent ID 重連去重、註冊更新與失效恢復、接收不受網站註冊阻塞、UAID 重置、落盤失敗不 ACK、Webhook 重啟重試與去重，以及 [RFC 8291 的公開解密向量](https://www.rfc-editor.org/rfc/rfc8291.html#section-5)。這些測試不需要真實 Cookie，也不會向 TwitCasting 修改訂閱；真實服務的首次註冊、重啟、斷網恢復及閒置後通知仍需另行實測。

## 敏感資料

- `.env` 內的 `TC_COOKIE` 可用來代表登入帳號，請勿提交到版本控制或貼到公開 issue。
- `state.json` 會保存 Push 私鑰、FCM Installation refresh token 與推播 token。請妥善保護並勿公開；若外洩，請撤銷相關憑證或重建狀態。
- Webhook 接收的是解密後的通知內容，請確認接收端有適當的存取控制。

## 服務相容性

本程式使用 TwitCasting 網站前端的推播註冊端點。該端點可能不屬於公開 API，且可能隨服務更新而變更。使用前請自行確認符合 TwitCasting 的現行服務條款；本工具不保證端點持續可用。

## 授權

本專案目前附有 GNU General Public License v3.0（GPL-3.0），詳見 [`LICENSE`](LICENSE)。

專案版權所有者：

```text
Copyright (C) 2026 jieri222
```

## 聯絡方式

- 問題回報：<https://github.com/jieri222/twitcasting-fcm-receiver/issues>
- 聯絡信箱：
