# M3 Mac セットアップ手順

対象: M3 MacBook Pro(夜間バッチ)。radio + VOICEVOX Engine + Ollama を載せる(設計書 §3)。
Mac が閉じている・電源が無い日はエピソード欠番で**正常**(縮退許容)。ここに冗長化・リトライ装置は作らない。

前提: Homebrew、Tailscale 参加済み、Pi 側のセットアップ(deploy/pi.md 1〜4章)完了。

**Tailscale アプリの設定で「ログイン時に起動」(Launch Tailscale at login)がオンになっていることを確認する** — オフのまま Mac を再起動すると tailnet が切れたままになり、03:00 の文字起こしが失敗する(2026-12-25 に発生。04:30 の radio はプリフライトが Tailscale を起こすが、文字起こしにその仕掛けは無い)。

コマンドのブロックには `#` のコメントが入っている。対話 zsh の既定では `#` 以降もコメント扱いされず**実行対象になる**ので、貼る前に一度 `setopt interactivecomments` を実行しておく(`~/.zshrc` に書けば以後は不要)。

ディレクトリ規約(以下この配置を前提にする):

```text
~/pulse/
├── bin/        radio バイナリと運用スクリプト(6章・10b章・ai.md 2章)
├── logs/       launchd の出力・VOICEVOX ログ
├── backups/    db/(pg_dump)と episodes/(ミラー)
├── voicevox_engine/   VOICEVOX Engine 展開先
└── .env        環境変数(deploy/env.mac.example から作成)
```

```bash
mkdir -p ~/pulse/{bin,logs,backups}
```

---

## 1. ffmpeg(U-6)

```bash
brew install ffmpeg
ffmpeg -version
```

## 2. Ollama + 軽量モデル(U-5)

```bash
brew install ollama
brew services start ollama        # ログイン時に自動起動
ollama pull qwen2.5:7b            # コードの既定モデル(OLLAMA_MODEL で差し替え可)
curl -s http://127.0.0.1:11434/api/tags   # 応答があれば OK
```

**このモデルは毎朝 radio-run.sh が事前ウォームする**(D-46 (2))。Ollama は要約・台本の
フォールバック連鎖の最終段で、クラウド2段(Gemini 無料枠の 429 / Groq 無料枠の TPM 上限)が
同時に落ちた日はここだけが番組を出せる。モデルがメモリに載っていないと最初の呼び出しが
ロード時間を丸ごと被り、実際に 2026-09-25 はそれで台本1本が 60 秒でタイムアウトして
欠番した。radio-run.sh は radio を起こす前に空プロンプトで `/api/generate` を叩き、
`keep_alive`(既定 40 分、`OLLAMA_WARM_KEEP_ALIVE` で変更可)の間モデルを常駐させる。

- ウォーム対象は **`~/pulse/.env` の `OLLAMA_MODEL`**(未設定ならコード既定の `qwen2.5:7b`)。
  `OLLAMA_MODEL` を変えたら **`ollama pull` も忘れずに**行う — 未 pull だとウォームが WARN で
  失敗し、その日 Ollama 段まで落ちたら欠番になる
- Ollama が落ちている日・未 pull の日はウォームを WARN でスキップして radio へ進む
  (§8: 欠番よりはマシ。radio 自体のリトライはしない)。ログは `~/pulse/logs/` の radio ログに
  `Ollama warmed:` / `WARN: Ollama warm-up failed` として残る
- radio 側のタイムアウトは **`RADIO_OLLAMA_TIMEOUT`(既定 240 秒)**。要約連鎖の
  `SUMMARIZER_TIMEOUT`(既定 60 秒)とは独立で、worker と違って radio には「次回クロールへ
  持ち越し」が無いため長めに取ってある(6章の .env で変更可)
- **`RADIO_OLLAMA_TIMEOUT` を上げるときは `RADIO_TIMEOUT`(既定 1 時間)も一緒に見直す**。
  クラウド2段が同時に落ちた日の LLM 呼び出しは 10 回あり(intro + ニュース8本 +
  アウトロ)、240 秒 × 10 回 = 最悪 40 分に VOICEVOX 合成・
  ffmpeg・rsync が加わって 1 時間に収まらないことがある。全段 Ollama の日も完走させたい
  なら `RADIO_TIMEOUT=1h30m`〜`2h` が目安(launchd は 04:30 起動、配信は朝なので長く
  取っても実害はない)

## 3. Ollama を Pi の worker から使えるようにする(tailnet 限定公開)

Pi の worker は要約フォールバックの最終段として Mac の Ollama を叩く(§8)。Ollama 自体は localhost のまま、**Tailscale の TCP フォワードで tailnet にだけ**開ける(LAN には出さない):

```bash
tailscale serve --bg --tcp 11434 tcp://localhost:11434
tailscale serve status    # 設定は再起動後も保持される
```

Pi 側 `deploy/.env` の `OLLAMA_HOST` は **Mac の Tailscale IP**(Mac 上で `tailscale ip -4` で確認)を指す: `http://<Mac の Tailscale IP>:11434`。**MagicDNS 名(`.ts.net`)は使えない** — tailscale serve の TCP フォワードは Host ヘッダを素通しし、Ollama の Host ヘッダ検証が `.ts.net` 名を 403 で拒否するため(Tailscale IP は許可される。実測確認済み)。Mac がスリープ中は失敗するが、未要約記事は次回クロールに持ち越されるだけ(縮退)。

## 4. VOICEVOX Engine(GUI 不要のエンジン単体、U-6)

現行(2026-07 時点)の Apple Silicon 向け配布は GitHub Releases の `voicevox_engine-macos-arm64-<ver>.7z.001`(分割 7z)。Docker イメージは x86_64 のみなので Mac では**ネイティブバイナリ**を使う。最新版は https://github.com/VOICEVOX/voicevox_engine/releases で確認(以下は 0.25.2 の例。バージョン部分だけ読み替える):

```bash
brew install sevenzip
cd ~/pulse
curl -LO https://github.com/VOICEVOX/voicevox_engine/releases/download/0.25.2/voicevox_engine-macos-arm64-0.25.2.7z.001
7zz x voicevox_engine-macos-arm64-0.25.2.7z.001
mv macos-arm64 voicevox_engine          # 展開先ディレクトリ名は ls で確認して合わせる
rm voicevox_engine-macos-arm64-0.25.2.7z.001
xattr -dr com.apple.quarantine ~/pulse/voicevox_engine   # Gatekeeper の隔離属性を外す
chmod +x ~/pulse/voicevox_engine/run
```

起動確認(初回はモデル読み込みで1分程度かかる):

```bash
~/pulse/voicevox_engine/run --host 127.0.0.1 --port 50021 &
curl -s http://127.0.0.1:50021/version    # バージョン文字列が返れば OK
kill %1
```

常駐はさせない。夜間は `radio-run.sh` が起動→終了後に停止する(手動検証時も同様に自動起動される)。

## 5. radio バイナリのビルド

radio は Mac ネイティブで動かす(Docker 不要)。**必要な Go は `.go-version` / `go.mod` の `go` ディレクティブが正**(2026-12-25 時点で **1.27.5**)。

この Mac の Go は **goenv** で管理する(PATH の先頭が goenv の shim)。goenv はリポジトリ直下の `.go-version` を読んで使う Go を決める。

```bash
cd <このリポジトリの checkout>
goenv install "$(cat .go-version)"
goenv rehash
go version
go build -o ~/pulse/bin/radio ./cmd/radio
```

- `goenv install` は未導入のときだけ実行する(導入済みの版は `goenv versions` で確認)
- `goenv rehash` は新しい版を入れた直後に shim を張り直すため
- `go version` に `.go-version` と同じ版が出ること

リポジトリ更新時は `go build` だけでビルドし直せばよい(`.go-version` が変わったときだけ上の `goenv install` が要る)。`deploy/scripts/` の変更は `git pull` では反映されないので、次で配置し直す(夜間バッチが動く 03:00〜06:00 は避ける)。**6章のブロックは流用しない** — `~/pulse/.env` を雛形で上書きする行が入っている:

```bash
cd <このリポジトリの checkout>
install -m 755 deploy/scripts/{radio-run,backup-pulse-db,alert-mail,morning-check}.sh ~/pulse/bin/
```

文字起こし worker(ai.md)を導入済みなら、これも:

```bash
install -m 755 deploy/scripts/transcribe-run.sh ~/pulse/bin/
```

スクリプトだけの更新なら launchd の再登録は不要。`deploy/launchd/` の plist が変わったときだけ、変わったジョブを1つずつ登録し直す(これも 03:00〜06:00 は避ける)。`JOB` は変わった plist の名前(`.plist` を除く)に書き換える。`com.pulse.radio` / `com.pulse.backup` / `com.pulse.morningcheck` / `com.pulse.transcribe` のどれも手順は同じ:

```bash
cd <このリポジトリの checkout>
JOB=com.pulse.radio
(
  set -e
  PLIST=~/Library/LaunchAgents/"${JOB:?}.plist"
  sed "s/CHANGEME/$(whoami)/g" "deploy/launchd/$JOB.plist" > "$PLIST.new"
  plutil -lint "$PLIST.new"
  mv "$PLIST.new" "$PLIST"
  launchctl bootout "gui/$(id -u)/$JOB" || true
  launchctl bootstrap "gui/$(id -u)" "$PLIST"
  launchctl print "gui/$(id -u)/$JOB" | head
  echo "登録完了: $JOB"
)
```

「登録完了」が出なければ登録が外れている可能性があるので、原因を直して同じブロックを再実行する。

**末尾の「停止・解除」と9章のブロックは流用しない** — 前者は全ジョブと自動ウェイク(`pmset`)まで解除し、後者は `launchctl kickstart` で本番の番組をその場で生成してしまう。

配置済みの radio がどのコミットのものかは、次で確かめられる(`vcs.modified=false` なら未コミットの変更を含まない):

```bash
go version -m ~/pulse/bin/radio | grep vcs
```

**Go を上げた PR を取り込んだときは、ビルドの前にこの Mac の Go も上げる**(D-45)。radio のビルドはこのマシンの Go で行われるため、`.go-version` の版が goenv に未導入だと go コマンド自体が

```text
goenv: version '1.27.5' is not installed (set by <checkout>/.go-version)
```

で失敗する(go.mod の検査より手前、goenv の shim の段階で止まる)。

補足(goenv を使わず Homebrew の Go だけの環境): `brew upgrade go` で go.mod の `go` ディレクティブ以上にする。古いままだと `GOTOOLCHAIN` が `local` なら `go: go.mod requires go >= 1.27.5 (running go 1.27.3; GOTOOLCHAIN=local)` で落ち、既定の `auto` なら要求版のツールチェーンを自動取得してビルドが通る。

いずれの経路でも、ビルドが落ちたまま**気付かないと当夜のエピソードが欠番になる**。CI は Pi 側の server / worker しか見ておらず、この取りこぼしを検出できない。

## 6. .env とラッパースクリプトの配置

```bash
cd <このリポジトリの checkout>
cp deploy/env.mac.example ~/pulse/.env
chmod 600 ~/pulse/.env
cp deploy/scripts/radio-run.sh deploy/scripts/backup-pulse-db.sh \
   deploy/scripts/alert-mail.sh ~/pulse/bin/
chmod +x ~/pulse/bin/radio-run.sh ~/pulse/bin/backup-pulse-db.sh ~/pulse/bin/alert-mail.sh
```

radio-run.sh は radio を起こす前に、(a) tailnet プリフライト、(b) VOICEVOX Engine の起動待ち、
(c) **Ollama モデルの事前ウォーム**(2章、D-46 (2))を行う。いずれも失敗しても radio へ進む
自己修復の仕掛けで、検知は radio の非ゼロ終了 + SMTP 直送が担う(朝チェックは公開フィードだけを見る。10b 章)。

`alert-mail.sh` は radio-run.sh / morning-check.sh が source する SMTP 直送ヘルパー。
radio が非ゼロ終了した朝は、DB(jobs テーブル)経由の通知に加えて Mac から直接
アラートメールが飛ぶ(2026-08-07 障害: tailnet 断で notify_error を積めず7日間沈黙、
の恒久対策)。SMTP 未設定・送信失敗でも radio の exit code は変わらない。

**メールが引用する `tail -n 20` は「その実行の stderr」である**(D-46 (3))。radio-run.sh は
radio の stderr を一時ファイルへ複製し、そこから tail する。以前は launchd のリダイレクト先
`~/pulse/logs/radio.err.log` を読んでいたため、**手で `radio-run.sh` を叩いた回**では
ヘッダ(exit code・時刻)だけが当該実行で、tail は前回の launchd 実行の古いログになっていた
(2026-09-25 実測)。一時ファイルは実行終了時に消える。永続ログは従来どおり
`~/pulse/logs/radio.{out,err}.log`(launchd 実行分のみ)で、メール本文にもパスが載る。

`~/pulse/.env` を編集(**値はファイルに直接記入。チャット等に貼らない**)。特に注意する3キー:

| キー | 意味 |
|---|---|
| `DATABASE_URL` | Pi の PostgreSQL を **tailnet 越し**に指す(`<pi の MagicDNS 名>:5433`、DB 名 `catchup-feed`)。パスワードは Pi 側 `deploy/.env` の `POSTGRES_PASSWORD` と同じ値。**URL 形式で書く**(radio-run.sh の tailnet プリフライトがここからホスト名を導出する。keyword DSN でも radio は動くが自動再接続が無効になる)。パスワードに `@` 等が入る場合はパーセントエンコードする |
| `RADIO_RSYNC_DEST` | `user@<pi の MagicDNS 名>:/home/<pi-user>/catchup-feed/episodes`。**Pi のホスト側パス**(pi.md 1章の `EPISODES_DIR` と同じ) |
| `RADIO_EPISODES_DIR` | `/data/episodes` 固定。DB に記録される **Pi のコンテナ内パス**(compose のマウントが対応を固定)。上と混同しない |

rsync は Tailscale ホスト名経由のみ。公開経路(radio.catchup-feed.com)にファイル転送は通さない。

## 7. Pi への ssh 鍵【ユーザー作業】

rsync(radio)とバックアップが使う。パスフレーズ無しの専用鍵でよい(tailnet 内限定):

```bash
ssh-keygen -t ed25519 -f ~/.ssh/id_ed25519_pulse -N '' -C 'pulse mac->pi'
ssh-copy-id -i ~/.ssh/id_ed25519_pulse.pub <pi-user>@<pi の MagicDNS 名>
```

`~/.ssh/config` に追記(radio の rsync と backup スクリプトが BatchMode で使えるように):

```text
Host <pi の MagicDNS 名>
    User <pi-user>
    IdentityFile ~/.ssh/id_ed25519_pulse
```

確認: `ssh <pi の MagicDNS 名> 'ls -ld ~/catchup-feed/episodes'`

## 8. 手動での動作確認(launchd 登録前に必ず)

```bash
# 台本まで(TTS・転送・DB 書込なし)。話者選定・プロンプト調整もこれ(D-2)
~/pulse/bin/radio-run.sh -dry-run

# 本番一式(VOICEVOX 自動起動 → 生成 → rsync → episodes INSERT → jobs)
~/pulse/bin/radio-run.sh

# 過去記事で試したいとき
~/pulse/bin/radio-run.sh -since 2026-07-01T00:00:00+09:00
```

`-dry-run` にも次の影響はある。新しい記事が無いときは `no new summarized articles` で終わり、それも正常。

- 失敗すると、SMTP を設定済みなら本番と同じ `[pulse] radio FAILED` のメールが飛ぶ。DB に届いていれば `notify_error` ジョブも積まれ、Pi の worker からも通知が来る
- 新しい記事があれば、台本生成に Gemini / Groq の無料枠を使う
- VOICEVOX が止まっていれば起動し、終了後に止める(もともと動いていたものは止めない)
- Ollama が動いていれば、ウォームしたモデルがしばらく(既定で最大40分)メモリに載る

成功したら Pi 側で確認: `EPISODES_DIR` に mp3 があり、公開フィード(購読中のポッドキャストアプリ、または `https://radio.catchup-feed.com/feeds/<token>/feed.xml`)にエピソードが載り、`NOTIFY_ERROR_EMAIL_TO` 宛に新着エピソードのメールが届く(`SMTP_ENABLED=true` のとき。D-29 で通知はメールへ一本化し、D-32 で友人向けメールは廃止した)。

## 9. launchd(04:30 実行)+ 自動ウェイク(U-10)

```bash
cd <このリポジトリの checkout>
sed "s/CHANGEME/$(whoami)/g" deploy/launchd/com.pulse.radio.plist \
  > ~/Library/LaunchAgents/com.pulse.radio.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.pulse.radio.plist
launchctl print gui/$(id -u)/com.pulse.radio | head   # 登録確認

# 即時テスト実行(翌朝を待たずに一連を検証できる)
launchctl kickstart gui/$(id -u)/com.pulse.radio
```

失敗時の挙動: リトライしない(plist に KeepAlive を付けていない)。radio が `notify_error` ジョブを積み、Pi の worker が管理者宛メールで通知する(D-29)。tailnet 断のように DB へ到達できない障害では jobs に積めないため、`radio-run.sh` が非ゼロ終了を検知して SMTP 直送でもアラートする(6章の `alert-mail.sh`)。ログは `~/pulse/logs/radio.{out,err}.log`。

【ユーザー作業】スリープからの自動ウェイク登録(クラムシェル運用は電源接続時のみ有効。欠番許容なので神経質にならなくてよい):

```bash
sudo pmset repeat wakeorpoweron MTWRFSU 04:25:00
pmset -g sched    # 登録確認
```

【注意】transcribe worker(deploy/ai.md)を入れる場合、このウェイクは **02:55 に
置き換える**(pmset の繰り返しウェイクは1本しか持てない。04:30 の radio へは
transcribe-run.sh の caffeinate ブリッジで繋ぐ)。手順は ai.md 6章。

## 10. バックアップ(§8: 夜間 pg_dump を Mac へ)

radio の後(05:15)に Mac が Pi から pg_dump を pull し、episodes/ もミラーする。スクリプトは 6章で配置済み。

```bash
# 手動で1回流して確認
~/pulse/bin/backup-pulse-db.sh
ls -lh ~/pulse/backups/db/

# launchd 登録
cd <このリポジトリの checkout>
sed "s/CHANGEME/$(whoami)/g" deploy/launchd/com.pulse.backup.plist \
  > ~/Library/LaunchAgents/com.pulse.backup.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.pulse.backup.plist
```

- dump 保持は 30 日(`PULSE_BACKUP_RETENTION_DAYS`)。episodes ミラーは `--delete` なしで蓄積(約 2.2GB/年)。**`--delete` を足さない** — Pi 側は D-4 により 45 日で消えるため、足すと古い mp3 がミラーからも消える。
- 月次の実在確認(定常運用): `ls -lt ~/pulse/backups/db | head` で直近の dump があることを見るだけ(1分)。
- Mac が閉じていた日はバックアップもスキップ(縮退)。Pi の DB は消えていないので翌晩の dump で追いつく。

## 10b. 朝チェック(D-29: 死活監視)

バックアップの後(05:45)に Mac から**公開フィード**(Cloudflare Tunnel 経由、既定 `https://radio.catchup-feed.com/`)を外形チェックし、**異常時のみ**メールで知らせる(`deploy/scripts/morning-check.sh`)。200/401 を正常とみなす(401 はトークン無しアクセスへの正規応答。スクリプトにフィードトークンを埋め込まないための設計)。「Pi は生きているが配信だけ死んでいる」故障モード(2026-07-22 停電障害の 502)を最大1日遅れで検知する。

**tailnet(Mac→Pi)の断は、朝チェックでは分からない**。以前は私的フィード(:8081)の確認が兼ねていたが、D-50 で私的フィードごと廃止した。検知は 04:30 の `radio-run.sh` が引き継ぐ:

- プリフライトが DB ホストへの到達を確かめ、届かなければ Tailscale の起動と `tailscale up` を試みる。直ればそのまま放送し、メールは飛ばない(radio ログに `tailnet preflight: recovered` が残る)
- 直らなければ radio が DB に接続できず非ゼロ終了し、**Mac から SMTP 直送で `[pulse] radio FAILED` のメールが飛ぶ**(tailnet を経由しないので断の最中でも届く。`SMTP_ENABLED=true` が前提)

検知の範囲は以前より狭い: radio が終わった後に切れた場合は、翌朝の radio まで分からない。03:00 の文字起こしと 05:15 のバックアップの失敗はログに残るだけで、メールは飛ばない。

```bash
# 配置(6章の bin/ と同じ流儀。alert-mail.sh は 6章で配置済みならそのままでよい)
cd <このリポジトリの checkout>
cp deploy/scripts/morning-check.sh deploy/scripts/alert-mail.sh ~/pulse/bin/
chmod +x ~/pulse/bin/morning-check.sh ~/pulse/bin/alert-mail.sh

# 手動で1回流して確認(正常なら "OK: [public] ... -> 401" と
# "morning check finished: public OK" が stderr に出る。
# 異常でも終了コードは常に 0 なので、判定はログの文言で行う)
~/pulse/bin/morning-check.sh
# 疑似異常テスト(存在しないホスト → ALERT。SMTP 設定済みなら実際にメールが届く。
# 未設定ならスキップのログだけ)
~/pulse/bin/morning-check.sh https://nonexistent.invalid/

# launchd 登録
sed "s/CHANGEME/$(whoami)/g" deploy/launchd/com.pulse.morningcheck.plist \
  > ~/Library/LaunchAgents/com.pulse.morningcheck.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.pulse.morningcheck.plist
```

- メール送信は `~/pulse/.env` の `SMTP_*` + `NOTIFY_ERROR_EMAIL_TO`(env.mac.example 参照)。`SMTP_ENABLED=false` の間は異常でもログに ALERT を残すだけで送信しない。資格情報は旧システムの msmtp 設定(`~/.msmtprc`)のアプリパスワードを `.env` に転記して `SMTP_ENABLED=true` にする(D-30、2026-07-26 送信テスト済み)。
- Mac の電源が入らなかった日はチェックもスキップ(縮退)。スリープ中に 05:45 を跨いだ日は launchd(StartCalendarInterval)の仕様で復帰時に1回遅延実行される。チェック内容は実行時刻に依存しないので、遅延実行でもそのまま有効。外部監視 SaaS は使わない(ゼロ円)。

## 停止・解除(参考)

```bash
launchctl bootout gui/$(id -u)/com.pulse.radio
launchctl bootout gui/$(id -u)/com.pulse.backup
launchctl bootout gui/$(id -u)/com.pulse.morningcheck
launchctl bootout gui/$(id -u)/com.pulse.transcribe
sudo pmset repeat cancel
```

`com.pulse.transcribe` は ai.md を入れている場合だけ。

**`tailscale serve` の `reset` は使わない** — 3章の Ollama の TCP フォワードまで消える。設定は
`tailscale serve status` で確認でき、Ollama の TCP 11434 だけがあるのが正しい。
