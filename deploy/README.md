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
- **朝の配信が終わった 06:00 以降に始め、翌 03:00 の文字起こしまでに終える**。Pi の入れ替え(手順2-2)は、毎時0分に始まるクロールの最中を避ける
- **データは何も消さない**。DB の古いテーブルと行、Pi の `~/catchup-feed/books/` と `episodes/*-private.mp3`、Mac の `~/pulse/backups/` には触れない。退避と削除は別の作業で、ここには書かない

**ブロックの読み方**: `(` から `)` までを1つのかたまりとして貼る。途中で1つでも失敗するとそこで止まり、
後ろは実行されない(ターミナルは閉じない)。**最後に「完了」の行が出たときだけ次へ進む**。
出なければ直前のエラーを直し、同じブロックをもう一度実行してよい。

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

**2-1. 控えを取る**(作成済みなら上書きしない):

```bash
(
  set -e
  cd ~/catchup-feed/catchup-feed-backend
  git status -sb
  test -z "$(git status --porcelain --untracked-files=no)"
  git fetch origin
  if [ -e ~/catchup-feed/d50-rollback ]; then
    echo "控えは作成済み(上書きしない)"
  else
    rm -rf ~/catchup-feed/d50-rollback.tmp
    mkdir -m 700 ~/catchup-feed/d50-rollback.tmp
    cp -p deploy/.env ~/catchup-feed/d50-rollback.tmp/env
    git rev-parse HEAD > ~/catchup-feed/d50-rollback.tmp/commit
    mv ~/catchup-feed/d50-rollback.tmp ~/catchup-feed/d50-rollback
  fi
  ls -l ~/catchup-feed/d50-rollback
  test -s ~/catchup-feed/d50-rollback/env
  test -s ~/catchup-feed/d50-rollback/commit
  git merge-base --is-ancestor "$(cat ~/catchup-feed/d50-rollback/commit)" b6867ce
  echo "2-1 完了: 控えに env と commit がそろった"
)
```

- ファイル名の一覧の直後で止まった: 未コミットの変更がある。内容を確かめて退避してからやり直す
- `cp` や `mkdir` で止まった: 空き容量と権限を直して再実行する(作りかけは `d50-rollback.tmp` に置かれ、次の実行で作り直される)
- `env` と `commit` が並んだ後で止まった: どちらかが空か、控えたコミットが撤去後のもの。空なら `rm -r ~/catchup-feed/d50-rollback` で消して再実行する。撤去後のものなら、次の1行で撤去前の最後のコミットに直して再実行する

  ```bash
  echo b6867ce > ~/catchup-feed/d50-rollback/commit
  ```

**2-2. 取り込み・ビルド・起動**(ビルド中は古いコンテナが動き続ける):

```bash
(
  set -e
  cd ~/catchup-feed/catchup-feed-backend
  test -s ~/catchup-feed/d50-rollback/env
  test -s ~/catchup-feed/d50-rollback/commit
  git switch main
  git pull --ff-only
  HEAD_REV="$(git rev-parse HEAD)"
  MAIN_REV="$(git rev-parse origin/main)"
  test "$HEAD_REV" = "$MAIN_REV"
  if grep -n BOOKS_DIR compose.yml deploy/compose.pi.yml; then
    echo "中止: compose が古い版のまま"
    exit 1
  fi
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env build server worker
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env up -d --wait
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env ps
  echo "2-2 完了: $HEAD_REV"
)
```

`--wait` は3コンテナが `healthy` になるまで待つ。**「2-2 完了」が出ないうちは、2-3 へ進まず `deploy/.env` も手で編集しない**
(古い compose は `BOOKS_DIR` が無いと起動しないため、次に Pi が再起動したとき配信が止まる)。
直せないときは「戻し方」へ。

**2-3. 新版で動いていることを確かめてから、`deploy/.env` を整理する**:

```bash
(
  set -e
  cd ~/catchup-feed/catchup-feed-backend
  test -s ~/catchup-feed/d50-rollback/env
  HEAD_REV="$(git rev-parse HEAD)"
  MAIN_REV="$(git rev-parse origin/main)"
  test "$HEAD_REV" = "$MAIN_REV"
  if grep -n BOOKS_DIR compose.yml deploy/compose.pi.yml; then
    echo "中止: compose が古い版のまま"
    exit 1
  fi
  for s in server worker; do
    RUNNING="$(docker inspect -f '{{.Image}}' "catchup-feed-$s")"
    BUILT="$(docker image inspect -f '{{.Id}}' "catchup-feed-$s")"
    OLD="$(docker exec "catchup-feed-$s" grep -cE 'book_chunks|FEED_PRIVATE_BASE_URL' /usr/local/bin/server || true)"
    echo "$s: 稼働中=$RUNNING ビルド済み=$BUILT 旧版の文字列=$OLD"
    test "$RUNNING" = "$BUILT"
    test "$OLD" = 0
  done
  VARS='BOOKS_DIR|FEED_PRIVATE_BASE_URL|PRIVATE_FEED_ADDR|QUIZ_[A-Z_]+'
  echo "消す変数:"
  grep -oE "^($VARS)=" deploy/.env || true
  sed -i -E "/^($VARS)=/d" deploy/.env
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env up -d --wait
  echo "2-3 完了"
)
```

稼働中とビルド済みのイメージ ID が一致し、`旧版の文字列=0` のときだけ変数を消す(撤去前の server には
`1` 以上で出る)。「消す変数:」が出る前に止まったら
`deploy/.env` は変わっていない。出た後に止まった場合は変数が消えているが、新しい compose は使わないので害はない。どちらも 2-2 からやり直す。最後の `up -d` は
どのコンテナも作り直さないのが正しい(消した変数はもう参照されていない)。

### 手順3. Mac — radio とスクリプトの入れ替え

最初に、このリポジトリの Mac 側の場所を変数に入れる(場所が違えば書き換える)。手順3・4と「戻し方」は**同じターミナル**で続ける:

```bash
CHECKOUT=~/catchup-feed/catchup-feed-backend
```

**3-1. 控えを取る**(作成済みなら上書きしない):

```bash
(
  set -e
  if [ -e ~/pulse/d50-rollback ]; then
    echo "控えは作成済み(上書きしない)"
  else
    rm -rf ~/pulse/d50-rollback.tmp
    mkdir -m 700 ~/pulse/d50-rollback.tmp
    cp -p ~/pulse/.env ~/pulse/d50-rollback.tmp/env
    cp -p ~/pulse/bin/{radio,radio-run.sh,morning-check.sh,backup-pulse-db.sh} ~/pulse/d50-rollback.tmp/
    git -C ~/pulse/catchup-feed-ai rev-parse HEAD > ~/pulse/d50-rollback.tmp/ai-commit
    mv ~/pulse/d50-rollback.tmp ~/pulse/d50-rollback
  fi
  ls -l ~/pulse/d50-rollback
  for f in env radio radio-run.sh morning-check.sh backup-pulse-db.sh ai-commit; do
    test -s ~/pulse/d50-rollback/"$f"
  done
  echo "3-1 完了: 控えに6ファイルがそろった"
)
```

`cp` で止まったら、原因(空き容量・権限・ファイルの有無)を直して再実行する(作りかけは次の実行で作り直される)。
一覧の後で止まったら控えが欠けている。`rm -r ~/pulse/d50-rollback` で消して再実行する(手順3-2 をまだ実行していない場合に限る)。

**3-2. ビルドと配置**。手元の checkout の状態に左右されないよう、最新の `origin/main` を別の場所に展開し、
中身を確かめてから配置する:

```bash
(
  set -e
  test -s ~/pulse/d50-rollback/radio
  git -C "${CHECKOUT:?}" fetch origin
  git -C "$CHECKOUT" worktree add --detach ~/pulse-radio-build origin/main
  cd ~/pulse-radio-build
  REV="$(git rev-parse HEAD)"
  go build -o bin/radio ./cmd/radio
  go version -m bin/radio | grep "vcs.revision=$REV"
  go version -m bin/radio | grep "vcs.modified=false"
  install -m 755 bin/radio deploy/scripts/{radio-run,morning-check,backup-pulse-db}.sh ~/pulse/bin/
  cmp bin/radio ~/pulse/bin/radio
  for f in radio-run morning-check backup-pulse-db; do
    cmp "deploy/scripts/$f.sh" ~/pulse/bin/"$f.sh"
  done
  git -C "$CHECKOUT" worktree remove ~/pulse-radio-build
  echo "3-2 完了: $REV"
)
```

配置した radio の版は、後からでも次で確かめられる。`vcs.revision` が「3-2 完了」のコミットと同じで、`vcs.modified=false` であること:

```bash
go version -m ~/pulse/bin/radio | grep vcs
```

- `go` の版で止まった: mac.md 5章のとおり Go を入れてから、下の片付けをして再実行する
- `git worktree add` が「already exists」「already registered」で止まった、または途中で止まって再実行する: 前回の作業フォルダか登録が残っている。次で片付けてから 3-2 を再実行する(1行目の「is not a working tree」は、登録が既に無いだけなので無視してよい)

  ```bash
  git -C "${CHECKOUT:?}" worktree remove --force ~/pulse-radio-build
  rm -rf ~/pulse-radio-build
  git -C "${CHECKOUT:?}" worktree prune
  ```

launchd の再登録は不要(呼び出すパスは変わらない)。

### 手順4. Mac — 文字起こし worker の更新と `.env` の整理

**手順1で0件を確認するまで実行しない。**

**4-1. 文字起こし worker の更新**:

```bash
(
  set -e
  cd ~/pulse/catchup-feed-ai
  test -s ~/pulse/d50-rollback/ai-commit
  git switch main
  git pull --ff-only
  git merge-base --is-ancestor c3adb19 HEAD
  uv sync
  uv run pulse-transcribe --help
  git log -1 --format='取り込んだコミット: %h %s'
  echo "4-1 完了"
)
```

`c3adb19` は書籍取り込みを撤去したマージコミットで、これを含まない版では止まる。

**4-2. `~/pulse/.env` の整理**。古いスクリプトが残っているうちは消さずに止まる:

```bash
(
  set -e
  test -s ~/pulse/d50-rollback/env
  if grep -nE 'PULSE_PRIVATE_FEED_CHECK_URL|PULSE_PI_BOOKS_DIR' ~/pulse/bin/morning-check.sh ~/pulse/bin/backup-pulse-db.sh; then
    echo "中止: スクリプトが古い版のまま。手順3-2 をやり直す"
    exit 1
  fi
  git -C ~/pulse/catchup-feed-ai merge-base --is-ancestor c3adb19 HEAD
  VARS='PULSE_PRIVATE_FEED_CHECK_URL|PULSE_PI_BOOKS_DIR|BOOKS_PRIVATE_BASE_URL|EMBEDDING_MODEL|RADIO_LEARNING_URL|BOOK_REVIEW_[A-Z_]+|PRIVATE_EPISODE_MAX_MINUTES|QUIZ_[A-Z_]+'
  echo "消す変数:"
  grep -oE "^($VARS)=" ~/pulse/.env || true
  sed -i '' -E "/^($VARS)=/d" ~/pulse/.env
  ls -l ~/pulse/.env
  echo "4-2 完了"
)
```

権限が `-rw-------` のままであること。

### 消してよい変数・残す変数

消し忘れても動作に影響はない(どこからも読まれない)。上の `sed` は下の「消してよい」だけを対象にしている。

| ファイル | 消してよい | 残す(似た名前・消すと壊れるもの) |
|---|---|---|
| Pi `deploy/.env` | `BOOKS_DIR` `FEED_PRIVATE_BASE_URL` `PRIVATE_FEED_ADDR` `QUIZ_*` | `TAILNET_IP`(PostgreSQL の公開先)、`EPISODES_DIR`、`FEED_PUBLIC_BASE_URL`、`OLLAMA_*`、そのほか全部 |
| Mac `~/pulse/.env` | `PULSE_PRIVATE_FEED_CHECK_URL` `PULSE_PI_BOOKS_DIR` `BOOKS_PRIVATE_BASE_URL` `EMBEDDING_MODEL` `RADIO_LEARNING_URL` `BOOK_REVIEW_OLLAMA_MODEL` `BOOK_REVIEW_CHUNKS` `PRIVATE_EPISODE_MAX_MINUTES` `QUIZ_*` | **`OLLAMA_HOST` `OLLAMA_MODEL` `RADIO_OLLAMA_TIMEOUT`(radio の最終フォールバック)**、`PULSE_FEED_CHECK_*`、`PULSE_PI_SSH`、`PULSE_PI_EPISODES_DIR`、`SMTP_*`、そのほか全部 |

### 手順5. 反映後の確認

**5-1. Pi — 稼働中の server / worker が新版で、公開ポートが1つだけであること**:

```bash
(
  set -e
  for s in server worker; do
    OLD="$(docker exec "catchup-feed-$s" grep -cE 'book_chunks|FEED_PRIVATE_BASE_URL' /usr/local/bin/server || true)"
    echo "$s: 旧版の文字列=$OLD"
    test "$OLD" = 0
  done
  docker port catchup-feed-server
  curl -fsS -o /dev/null -w 'health %{http_code}\n' http://127.0.0.1:8090/health
  echo "5-1 完了"
)
```

`docker port` の出力が `8080/tcp -> 127.0.0.1:8090` の1行だけであること。版の判定には、撤去したテーブル名と
環境変数名がバイナリに残っているかを使う(撤去した URL へのアクセスでは判定できない。未ログインだと、
存在しないパスも 401 になる)。

**5-2. Mac — `:8081` に接続できないこと**。1行目は Pi の MagicDNS 名に書き換える:

```bash
PI_HOST=CHANGEME-pi.tailnet-name.ts.net
```

```bash
(
  set -e
  nc -z -G 5 "${PI_HOST:?}" 5433
  if nc -z -G 5 "$PI_HOST" 8081; then
    echo "NG: 8081 に接続できてしまう"
    exit 1
  fi
  echo "5-2 完了: 5433 は到達でき、8081 は閉じている"
)
```

先に 5433 への接続を確かめるのは、tailnet が切れているだけの状態を「閉じている」と取り違えないため。

**5-3. Mac — 公開フィードが取得できること**。まず次の1行**だけ**を実行し、購読 URL
(`https://radio.catchup-feed.com/feeds/<token>/feed.xml`)を貼って Enter(画面にも履歴にも残らない):

```bash
read -rs FEED_URL
```

続けて実行し、`200` が出れば OK。ポッドキャストアプリの手動更新でも確かめる:

```bash
curl -s -o /dev/null -w '%{http_code}\n' "$FEED_URL"
unset FEED_URL
```

**5-4. Mac — 運用スクリプトを手で動かす**:

```bash
~/pulse/bin/morning-check.sh
```

```bash
~/pulse/bin/backup-pulse-db.sh
```

```bash
~/pulse/bin/radio-run.sh -dry-run
```

- 朝チェック: `morning check finished: public OK` が出る。**異常時も終了コードは 0** なので文言で判定する
- バックアップ: `dump saved` と `episodes mirror OK` が出て、books の行が出ない
- radio: 台本が表示されて `radio exited with code 0`。今朝の配信以降に新しい記事が無ければ `no new summarized articles` で終わり、それも正常

`-dry-run` は番組を作らない(音声合成・転送・エピソードの登録をしない)が、次の影響はある:

- 失敗すると、本番と同じ `[pulse] radio FAILED` のメールが実際に飛ぶ。DB に届いていれば `notify_error` ジョブも積まれ、Pi からも通知が来る
- 新しい記事があれば、台本生成に Gemini / Groq の無料枠を使う
- VOICEVOX が起動していなければ起動して終了後に止め、`~/pulse/logs/voicevox.log` に追記する。Ollama のモデルは最大40分メモリに載る

管理画面にログインでき、ソースと記事が表示されることも見る。翌朝は、エピソードが1本だけ届き、私的フィードのアラートメールが来ないことを確認する。

### 戻し方

データを消していないので、いつでも元に戻せる。**Pi だけ戻しても動く**(新しい radio と朝チェックは、古い server のままでも正常に動く)。
**Mac の朝チェックを戻すのは、Pi も戻したときだけ**(新しい Pi に古い朝チェックを組み合わせると毎朝アラートが飛ぶ)。

**私的エピソードは、この手順で戻しても作られない**。Mac の radio は 2026-12-25 に通常配信1本の版(b6867ce)へ
入れ替え済みで、控えに入るのもその版。それより前の版は `~/pulse/bin/radio.bak-20261225` にある。

Pi(`.env` を先に戻す。古い compose は `BOOKS_DIR` が無いと起動しない):

```bash
(
  set -e
  cd ~/catchup-feed/catchup-feed-backend
  test -s ~/catchup-feed/d50-rollback/env
  test -s ~/catchup-feed/d50-rollback/commit
  cp -p ~/catchup-feed/d50-rollback/env deploy/.env
  git switch --detach "$(cat ~/catchup-feed/d50-rollback/commit)"
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env build server worker
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env up -d --wait
  docker compose -f compose.yml -f deploy/compose.pi.yml --env-file deploy/.env ps
  echo "Pi の戻し完了"
)
```

Mac:

```bash
(
  set -e
  for f in env radio radio-run.sh morning-check.sh backup-pulse-db.sh ai-commit; do
    test -s ~/pulse/d50-rollback/"$f"
  done
  cp -p ~/pulse/d50-rollback/env ~/pulse/.env
  install -m 755 ~/pulse/d50-rollback/{radio,radio-run.sh,morning-check.sh,backup-pulse-db.sh} ~/pulse/bin/
  cd ~/pulse/catchup-feed-ai
  git switch --detach "$(cat ~/pulse/d50-rollback/ai-commit)"
  uv sync
  echo "Mac の戻し完了"
)
```

再び新しい構成へ進めるときは、手順1からやり直す(控えは最初のものがそのまま使われる)。

3朝の確認が終わったら、`.env` の複製(秘密情報を含む)である控えを両方で削除する:
Pi は `rm -r ~/catchup-feed/d50-rollback`、Mac は `rm -r ~/pulse/d50-rollback`。
