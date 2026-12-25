# deploy/ — pulse デプロイ・運用資材

Phase 1 設計書 §3(ホスト配置)・§8(バックアップ・縮退)・§9(旧システム停止)と
Phase 2 設計書 §3・§5・§7(transcribe worker)の実体。書籍・私的フィード・学習ループは
D-50 で廃止した(本番への反映手順は下の「[移行手順](#移行手順-通常配信への一本化d-501回限り)」)。
入口はこの4つ:

| ファイル | 対象 | 内容 |
|---|---|---|
| [pi.md](pi.md) | Raspberry Pi 5 | PostgreSQL / server / worker / episodes / Cloudflare Tunnel |
| [mac.md](mac.md) | M3 MacBook Pro | VOICEVOX / Ollama / ffmpeg / radio / launchd / バックアップ / 朝チェック |
| [ai.md](ai.md) | M3 MacBook Pro | transcribe worker(catchup-feed-ai)導入と他サービス連携(D-10) |
| [legacy-shutdown.md](legacy-shutdown.md) | Pi | 初代 catchup-feed の計画停止(§9)。**2026-07-06 に完了済みの記録**と、停止後の棚卸しで見つかった残骸のチェックリスト |

構成物:

```text
deploy/
├── compose.pi.yml            # Pi 固有 override(ルート compose.yml に重ねる)
├── env.pi.example            # Pi 側 .env の雛形(キーのみ。値は書かない)
├── env.mac.example           # Mac 側 ~/pulse/.env の雛形(同上)
├── cloudflared/
│   └── config.example.yml    # 既存トンネルへの ingress 追加例
├── systemd/
│   └── pulse.service         # ブート時に tailscaled 後で compose up する oneshot
├── launchd/
│   ├── com.pulse.transcribe.plist   # 03:00 JST 文字起こし(deadline 04:15)
│   ├── com.pulse.radio.plist        # 04:30 JST radio バッチ
│   ├── com.pulse.backup.plist       # 05:15 JST DB バックアップ(Mac が Pi から pull)
│   └── com.pulse.morningcheck.plist # 05:45 JST 朝チェック(公開フィードの外形、D-29)
└── scripts/
    ├── transcribe-run.sh     # launchd → pulse-transcribe のラッパー(.env 読込 + 04:30 へのブリッジ)
    ├── radio-run.sh          # launchd → radio のラッパー(.env 読込 + VOICEVOX 起動 + tailnet プリフライト)
    ├── backup-pulse-db.sh    # pg_dump pull + episodes ミラー(Mac 側で実行)
    ├── morning-check.sh      # 公開フィードの外形チェック(Mac 側、異常時のみメール)
    ├── pi-health-check.sh    # Pi ローカル5分監視(cron + msmtp、状態遷移時のみメール。D-30-2)
    └── alert-mail.sh         # SMTP 直送ヘルパー(radio-run.sh / morning-check.sh が source する)
```

原則(CLAUDE.md 準拠): ゼロ円 / 監視スタックなし / 縮退許容(リトライ装置を付けない)。
秘密の値(パスワード・API キー・Webhook URL)はこのディレクトリにもチャットにも書かない。
`.env` に直接記入する(`.gitignore` 済み)。

---

## 移行手順: 通常配信への一本化(D-50、1回限り)

稼働中の Pi と Mac を、私的フィード・書籍・学習ループの無い構成へ切り替える【ユーザー作業】。
新規セットアップでは不要。3朝の運用確認が済んだら、この節は削除してよい。

- **Pi と Mac を同じ日に反映する**。Pi だけだと、古い朝チェックが毎朝「私的フィード異常」のメールを送る
- **朝の配信が終わった 06:00 以降に始め、翌 03:00 の文字起こしまでに終える**。Pi の入れ替え(手順2の `up -d`)は、毎時0分に始まるクロールの最中を避ける
- **データは何も消さない**。DB の古いテーブルと行、Pi の `~/catchup-feed/books/` と `episodes/*-private.mp3`、Mac の `~/pulse/backups/` には触れない。退避と削除は別の作業で、ここには書かない
- `<pi>` は Pi の MagicDNS 名、`<checkout>` は Mac 側のこのリポジトリの場所に読み替える

### 手順0. 準備

開いたままの管理画面のタブと PWA を再読み込みする(古い画面は撤去済みの API を呼び続ける)。
Mac で、今朝のバックアップがあることを確認する:

```bash
ls -lt ~/pulse/backups/db | head -3
```

### 手順1. 未処理の `book_ingest` が0件であることを確認(Pi)

```bash
docker exec catchup-feed-postgres psql -U catchup-feed -d catchup-feed -tAc \
  "SELECT count(*) FROM jobs WHERE kind='book_ingest' AND status IN ('pending','running');"
```

`0` 以外なら**ここで中止する**。新しい文字起こし worker は `book_ingest` を処理しないため、先へ進むと
永久に残る。現行の worker が動く次の夜(03:00)を待って確認し直す。数が減らないときは
`~/pulse/.env` の `BOOKS_PRIVATE_BASE_URL` が未設定の可能性がある。

### 手順2. Pi — server / worker の入れ替え

控えを取る(2回目以降の実行では上書きしない):

```bash
cd ~/catchup-feed/catchup-feed-backend
git status -sb
git fetch origin
if mkdir -m 700 ~/catchup-feed/d50-rollback; then
  cp -p deploy/.env ~/catchup-feed/d50-rollback/env
  git rev-parse HEAD > ~/catchup-feed/d50-rollback/commit
fi
git merge-base --is-ancestor "$(cat ~/catchup-feed/d50-rollback/commit)" b6867ce && echo "控え OK"
```

`git status -sb` に未コミットの変更が出ず、最後に `控え OK` が出ること。出ないときは、控えたコミットが
撤去後のものなので、`echo b6867ce > ~/catchup-feed/d50-rollback/commit` で撤去前の最後のコミットに直す。

取り込み・ビルド・起動(ビルド中は古いコンテナが動き続ける):

```bash
git switch main
git pull --ff-only
docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env build server worker
docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env up -d
docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env ps
```

3コンテナとも `healthy` になったら、`deploy/.env` から不要な変数を消す。1行目は消える変数の**名前だけ**を表示する:

```bash
grep -oE '^(BOOKS_DIR|FEED_PRIVATE_BASE_URL|PRIVATE_FEED_ADDR|QUIZ_[A-Z_]+)=' deploy/.env
sed -i -E '/^(BOOKS_DIR|FEED_PRIVATE_BASE_URL|PRIVATE_FEED_ADDR|QUIZ_[A-Z_]+)=/d' deploy/.env
docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env up -d
```

最後の `up -d` はどのコンテナも作り直さず `Running` / `Healthy` と出るのが正しい(消した変数はもう参照されていない)。

### 手順3. Mac — radio とスクリプトの入れ替え

控えを取る(2回目以降の実行では上書きしない):

```bash
if mkdir -m 700 ~/pulse/d50-rollback; then
  cp -p ~/pulse/.env ~/pulse/d50-rollback/env
  cp -p ~/pulse/bin/{radio,radio-run.sh,morning-check.sh,backup-pulse-db.sh} ~/pulse/d50-rollback/
  git -C ~/pulse/catchup-feed-ai rev-parse HEAD > ~/pulse/d50-rollback/ai-commit
fi
ls -l ~/pulse/d50-rollback
```

`env` `radio` スクリプト3本 `ai-commit` の6つが並ぶこと。続けて、手元の checkout の状態に左右されないよう
最新の `main` を別の場所に展開してビルド・配置する(Go の版で止まったら mac.md 5章):

```bash
cd <checkout>
git fetch origin
git worktree add --detach ~/pulse-radio-build origin/main
cd ~/pulse-radio-build
go build -o ~/pulse/bin/radio ./cmd/radio
install -m 755 deploy/scripts/{radio-run,morning-check,backup-pulse-db}.sh ~/pulse/bin/
ls -l ~/pulse/bin
cd <checkout>
git worktree remove ~/pulse-radio-build
```

`radio` と3本のスクリプトの更新時刻が今になっていること。launchd の再登録は不要(呼び出すパスは変わらない)。

### 手順4. Mac — 文字起こし worker の更新と `.env` の整理

**手順1で0件を確認するまで実行しない。**

```bash
git -C ~/pulse/catchup-feed-ai pull --ff-only
cd ~/pulse/catchup-feed-ai
uv sync
uv run pulse-transcribe --help
```

ヘルプが出れば OK。次に `~/pulse/.env` から不要な変数を消す。1行目は消える変数の**名前だけ**を表示する:

```bash
grep -oE '^(PULSE_PRIVATE_FEED_CHECK_URL|PULSE_PI_BOOKS_DIR|BOOKS_PRIVATE_BASE_URL|EMBEDDING_MODEL|RADIO_LEARNING_URL|BOOK_REVIEW_[A-Z_]+|PRIVATE_EPISODE_MAX_MINUTES|QUIZ_[A-Z_]+)=' ~/pulse/.env
sed -i '' -E '/^(PULSE_PRIVATE_FEED_CHECK_URL|PULSE_PI_BOOKS_DIR|BOOKS_PRIVATE_BASE_URL|EMBEDDING_MODEL|RADIO_LEARNING_URL|BOOK_REVIEW_[A-Z_]+|PRIVATE_EPISODE_MAX_MINUTES|QUIZ_[A-Z_]+)=/d' ~/pulse/.env
ls -l ~/pulse/.env
```

権限が `-rw-------` のままであること。

### 消してよい変数・残す変数

消し忘れても動作に影響はない(どこからも読まれない)。上の `sed` は下の「消してよい」だけを対象にしている。

| ファイル | 消してよい | 残す(似た名前・消すと壊れるもの) |
|---|---|---|
| Pi `deploy/.env` | `BOOKS_DIR` `FEED_PRIVATE_BASE_URL` `PRIVATE_FEED_ADDR` `QUIZ_*` | `TAILNET_IP`(PostgreSQL の公開先)、`EPISODES_DIR`、`FEED_PUBLIC_BASE_URL`、`OLLAMA_*`、そのほか全部 |
| Mac `~/pulse/.env` | `PULSE_PRIVATE_FEED_CHECK_URL` `PULSE_PI_BOOKS_DIR` `BOOKS_PRIVATE_BASE_URL` `EMBEDDING_MODEL` `RADIO_LEARNING_URL` `BOOK_REVIEW_OLLAMA_MODEL` `BOOK_REVIEW_CHUNKS` `PRIVATE_EPISODE_MAX_MINUTES` `QUIZ_*` | **`OLLAMA_HOST` `OLLAMA_MODEL` `RADIO_OLLAMA_TIMEOUT`(radio の最終フォールバック)**、`PULSE_FEED_CHECK_*`、`PULSE_PI_SSH`、`PULSE_PI_EPISODES_DIR`、`SMTP_*`、そのほか全部 |

### 手順5. 反映後の確認

Pi — 公開ポートが `8080/tcp -> 127.0.0.1:8090` の1行だけであること:

```bash
docker port catchup-feed-server
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8090/health
```

Mac — `:8081` に接続できないこと。5433 が成功することも併せて見る(両方失敗なら tailnet が切れているだけで、確認になっていない):

```bash
nc -z -G 5 <pi> 5433 && echo "5433 OK(tailnet は生きている)"
nc -z -G 5 <pi> 8081 || echo "8081 接続不可 = OK"
```

Mac — 公開フィードが取得できること。まず次の1行**だけ**を実行し、購読 URL
(`https://radio.catchup-feed.com/feeds/<token>/feed.xml`)を貼って Enter(画面にも履歴にも残らない):

```bash
read -rs FEED_URL
```

続けて実行し、`200` が出れば OK。ポッドキャストアプリの手動更新でも確かめる:

```bash
curl -s -o /dev/null -w '%{http_code}\n' "$FEED_URL"
unset FEED_URL
```

Mac — 運用スクリプトを手で動かす:

```bash
~/pulse/bin/morning-check.sh
~/pulse/bin/backup-pulse-db.sh
~/pulse/bin/radio-run.sh -dry-run
```

- 朝チェック: `morning check finished: public OK` が出る。**異常時も終了コードは 0** なので文言で判定する
- バックアップ: `dump saved` と `episodes mirror OK` が出て、books の行が出ない
- radio: 台本が表示されて `radio exited with code 0`。今朝の配信以降に新しい記事が無ければ `no new summarized articles` で終わり、それも正常

管理画面にログインでき、ソースと記事が表示されることも見る。翌朝は、エピソードが1本だけ届き、私的フィードのアラートメールが来ないことを確認する。

### 戻し方

データを消していないので、いつでも元に戻せる。**Pi だけ戻しても動く**(新しい radio と朝チェックは、古い server のままでも正常に動く)。
**Mac の朝チェックを戻すのは、Pi も戻したときだけ**(新しい Pi に古い朝チェックを組み合わせると毎朝アラートが飛ぶ)。

Pi(古い compose は `BOOKS_DIR` が無いと起動しないため、`.env` も必ず戻す):

```bash
cd ~/catchup-feed/catchup-feed-backend
git switch --detach "$(cat ~/catchup-feed/d50-rollback/commit)"
cp -p ~/catchup-feed/d50-rollback/env deploy/.env
docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env build server worker
docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env up -d
```

Mac:

```bash
cp -p ~/pulse/d50-rollback/env ~/pulse/.env
cp -p ~/pulse/d50-rollback/{radio,radio-run.sh,morning-check.sh,backup-pulse-db.sh} ~/pulse/bin/
git -C ~/pulse/catchup-feed-ai switch --detach "$(cat ~/pulse/d50-rollback/ai-commit)"
cd ~/pulse/catchup-feed-ai
uv sync
```

再び新しい構成へ進めるときは、手順1からやり直す(`git -C ~/pulse/catchup-feed-ai switch main` を手順4の前に行う)。

3朝の確認が終わったら、`.env` の複製(秘密情報を含む)である控えを両方で削除する:
Pi は `rm -r ~/catchup-feed/d50-rollback`、Mac は `rm -r ~/pulse/d50-rollback`。
