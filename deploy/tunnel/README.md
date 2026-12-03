# xsh MCPと常駐workerを既存マシン + Cloudflare Tunnelでホストする

このディレクトリは、stdio専用の `xsh mcp` を既存の常時稼働マシン上でStreamable HTTP (`/mcp`) / SSE (`/sse`) のMCPサーバーとして動かし、Cloudflare Tunnel経由で安全に公開するための構成です。optionalの `xsh worker` を有効にすると、通知監視を常駐化し、AI側には差分だけを返せます。Cloudflare Workers PaidやContainersは不要です。

## 構成

```text
MCP client / Cloudflare MCP Portal
  -> https://xsh-mcp.<your-domain>/mcp
  -> Cloudflare Access (Managed OAuth)
  -> Cloudflare Tunnel
  -> cloudflared container
  -> xsh-mcp container (mcp-proxy)
  -> xsh mcp (stdio)

optional consumer
  -> https://xsh-worker.<your-domain>/events?since=<seq>
  -> Cloudflare Access
  -> Cloudflare Tunnel
  -> xsh-worker container
  -> xsh worker notifications (state + NDJSON volume)
```

`xsh-mcp` containerはホストのポートへ公開されず、同じDocker network内の `cloudflared` からだけ到達できます。外部認証はCloudflare Accessに集約します。

optionalの `xsh-worker` は、AIがMCPでXを直接ポーリングする代わりに、通知を常駐workerへ集めて差分だけ返すための構成です。`/digest` と `/events?since=<seq>` を返します。worker API自体には認証がないので、外部公開する場合も必ずCloudflare Accessで保護してください。

## 前提

### 常時稼働マシン側

- DockerとDocker Compose plugin
- マシンがスリープしないこと
- XのCookie (`auth_token` / `ct0`)

### Cloudflare側

- Cloudflare Free planで利用中のドメイン（例: `example.com`）
- Zero Trust organization（Free planで可）
- 上記ドメイン上で使うhostname
  - xsh上流: `xsh-mcp.<your-domain>`
  - MCP Portal: `mcp.<your-domain>`
  - worker APIを外部から使う場合のみ: `xsh-worker.<your-domain>`

ドメインをまだ持っていない場合は、既存ドメインをCloudflare DNSへ移管するのが確実です。無料で用意する場合は、Public Suffix Listに入っていてNS delegationできる次のような選択肢があります。

- DigitalPlat FreeDomainの `.dpdns.org` / `.qzz.io` / `.us.kg` / `.xx.kg`: 比較的早く使えますが、無料提供者の運用・審査・利用規約に依存します
- `eu.org`: 実績は長い一方、人工審査で数日〜数週間かかることがあります

いずれも無料ドメインなので、重要な本番用途ではなく個人の実験用途向けです。

#### eu.orgを使う場合の順序

1. 4文字以上の希望名を決めます（例: `<your-name>.eu.org`）
2. Cloudflareダッシュボードで **Onboard a domain** から `<your-name>.eu.org` を追加し、Free planを選びます
3. Cloudflareが割り当てた2つのnameserverを控えます
4. [nic.eu.org](https://nic.eu.org/)でアカウント作成・メール認証を行います
5. `<your-name>.eu.org` を申請し、nameserverにはCloudflareの2件を入れます
6. eu.org側の承認とDNS delegationを待ちます
7. Cloudflare側のstatusがActiveになったら、TunnelやPortalのDNS recordを作成できます

eu.orgはNS delegationだけを提供します。A/CNAMEなどの通常recordはCloudflare側で管理します。

### Raspberry Piでの前提

Raspberry Pi 5と64bit Raspberry Pi OSを推奨します。xsh本体は軽いので実行だけなら1GBでも動く想定ですが、Pi上でimageをbuildする場合は2GB以上を推奨します。既存PC/Macでarm64 imageを事前buildしてPiへコピーするなら、1GBモデルでも運用しやすいです。

必要な周辺機器:

- 対応するUSB-C電源
- 32GB以上のmicroSDカード
- 放熱用のケースまたはヒートシンク

Docker未導入なら、公式の手順でDocker EngineとDocker Compose pluginを入れてください。簡単な初期化例:

```sh
curl -fsSL https://get.docker.com | sh
sudo usermod -aG docker "$USER"
```

再ログイン後に `docker version` と `docker compose version` が動けば十分です。container imageはmulti-arch base imageからbuildするため、Pi上でbuildすればarm64向けになります。

#### 既存PC/Macでarm64 imageを事前buildする場合

Pi上でのbuild時間とメモリ使用量を減らせます。PC/Mac側で次を実行します。

```sh
git clone https://github.com/hashimoto-katsuaki-eng/xsh.git
cd xsh
docker buildx build --platform linux/arm64 -f deploy/tunnel/Dockerfile -t xsh-mcp:latest --load .
docker save xsh-mcp:latest | gzip > xsh-mcp-arm64.tar.gz
scp xsh-mcp-arm64.tar.gz pi@<pi-address>:/home/pi/
```

Pi側でloadします。

```sh
gunzip -c /home/pi/xsh-mcp-arm64.tar.gz | docker load
```

この場合も `deploy/tunnel/docker-compose.yml` と `.env` はPi側に必要です。imageが既にあれば、`docker compose up -d` はbuild済みimageを使います。`--build` を付けるとPi上で再buildします。

## 1. Cloudflare Tunnelを作成

1. Cloudflareダッシュボードで **Zero Trust > Networks > Connectors > Tunnels** を開きます
2. **Create a tunnel** を選択し、connectorは **cloudflared** を選びます
3. tunnel名は例えば `xsh-mcp` にします
4. 次の画面に表示されるinstall commandではなく、**connector token** だけを控えます。後で `.env` の `TUNNEL_TOKEN` に入れます
5. Public hostnameを追加します
   - Subdomain: `xsh-mcp`
   - Domain: `<your-domain>`
   - Service type: `HTTP`
   - URL: `xsh-mcp:8080`
6. worker APIを外部から使う場合は、同じTunnelに2つ目のPublic hostnameを追加します
   - Subdomain: `xsh-worker`
   - Domain: `<your-domain>`
   - Service type: `HTTP`
   - URL: `xsh-worker:8081`

`xsh-mcp` と `xsh-worker` はホスト名ではなく、docker-compose内のservice名です。`cloudflared` containerから名前解決されます。workerを使わない場合は2つ目のhostnameは不要です。

## 2. 常時稼働マシンに配置

```sh
git clone https://github.com/hashimoto-katsuaki-eng/xsh.git
cd xsh/deploy/tunnel
cp .env.example .env
chmod 600 .env
```

`.env` に次を入れます。

```sh
X_AUTH_TOKEN=<Xのauth_token>
X_CT0=<Xのct0>
TUNNEL_TOKEN=<Cloudflare Tunnelのconnector token>
```

MCPだけを起動します。

```sh
docker compose up -d --build
docker compose ps
docker compose logs -f
```

通知監視workerも一緒に起動する場合はprofileを有効にします。

```sh
docker compose --profile worker up -d --build
```

workerは通知を `/data/worker/notifications-state.json` と `/data/worker/notifications.ndjson` を含むDocker volumeへ保存します。既定では `notifications` を監視します。検索や特定ユーザーを監視したい場合は `docker-compose.yml` の `command` を例えば `worker`, `search`, `<query>` や `worker`, `user`, `<handle>` に変えてください。state/eventsファイル名もsourceごとに分けてください。

container network内からは次で確認できます。

```sh
docker compose exec xsh-worker node -e "fetch('http://127.0.0.1:8081/digest').then(async r=>console.log(await r.text()))"
```

container内部のhealth checkでは `/ping` を確認しています。手動確認は次でできます。

```sh
docker compose exec xsh-mcp node -e "fetch('http://127.0.0.1:8080/ping').then(async r=>console.log(await r.text()))"
```

`pong` が返ればxsh MCPは動いています。

## 3. Cloudflare Accessで保護

1. **Zero Trust > Access controls > Applications** でself-hosted applicationを作成します
2. Application domainに `xsh-mcp.<your-domain>` を指定します
3. Access policyで利用者のメールアドレスだけをAllowします
4. applicationの **Advanced settings** で **Managed OAuth** を有効にします
5. Dynamic Client Registrationを有効にし、Allowed redirect URIsに少なくとも次を入れます

```text
https://dash.cloudflare.com/*
https://oauth-callbacks.cloudflareaccess.com/cdn-cgi/access/outbound-oauth-callback
https://mcp.<your-domain>/servers-callback
```

`mcp.<your-domain>` は後で作るMCP Portalのhostnameです。Portal側で **Use the Cloudflare-hosted OAuth callback** を使う場合でも、DCR/管理者認証では `dash.cloudflare.com` のcallbackが使われます。

推奨設定:

- Access token lifetime: `5m` または `15m`
- Grant session duration: `1w` または `2w`

これで、未認証の外部クライアントはCloudflare Accessで止められます。Tunnel外からcontainerへ直接到達する経路は作らないでください。

worker APIを外部から使う場合は、`xsh-worker.<your-domain>` にも同じ利用者だけをAllowするself-hosted applicationを作ってください。workerには通知本文や投稿本文が入るため、AccessなしのPublic hostnameを作らないでください。

AIやcronなどの非対話型clientから呼ぶ場合は、Cloudflare Accessのservice tokenを発行し、`CF-Access-Client-Id` / `CF-Access-Client-Secret` headerで認証する構成にしてください。service tokenは強い認証情報なのでGitへコミットせず、利用側のsecret管理に入れます。

worker側の確認例:

```sh
curl \
  -H "CF-Access-Client-Id: $CF_ACCESS_CLIENT_ID" \
  -H "CF-Access-Client-Secret: $CF_ACCESS_CLIENT_SECRET" \
  'https://xsh-worker.<your-domain>/digest'

curl \
  -H "CF-Access-Client-Id: $CF_ACCESS_CLIENT_ID" \
  -H "CF-Access-Client-Secret: $CF_ACCESS_CLIENT_SECRET" \
  'https://xsh-worker.<your-domain>/events?since=0&limit=20'
```

`/events` の応答にある `next_since` を保存し、次回は `since=<next_since>` で呼ぶと新着差分だけを取得できます。`has_more: true` の場合は同じ手順でもう1ページ読んでください。`truncated: true` の場合は保持windowより古いイベントを要求しているため、NDJSON側の全量ログかstateを使って再同期してください。

## 4. MCP Portalへ登録

1. **Zero Trust > Access controls > MCP Portals > MCP servers** で **Add MCP server** を開きます
2. HTTP URLに次を入れます

```text
https://xsh-mcp.<your-domain>/mcp
```

3. OAuth credentialsは **Automatic / DCR** を選びます
4. 初回接続時にAccessのOAuth認証画面が出たら、Allow対象のユーザーでログインします
5. server statusが `Ready` になるまで待ちます

Access側のAllowed redirect URIsが不足している場合は、表示されたcallback URLを追加して再接続してください。

## 5. MCP Portalを作成

1. **Zero Trust > Access controls > MCP Portals** で **Add server portal** を開きます
2. Custom domainに `mcp.<your-domain>` を指定します
3. `xsh` serverを追加します
4. Portal自体のAccess policyでも利用者を制限します
5. tool filterで、初期状態は読み取り系だけに限定するのを推奨します

`xsh` には `post_tweet`、`delete_tweet`、`follow`、`dm_*` などアカウントを変更するtoolsもあります。Portal側で少なくとも次のような読み取り系だけを有効化してください。

- `auth_status`
- `get_*`
- `list_*`
- `search`

## 6. 接続確認

Portalの `/mcp` endpointへMCP clientを接続し、最初に表示されるOAuth認証を完了します。`xsh` namespace経由で `auth_status` を呼び、`authenticated: true` / `valid: true` が返れば成功です。

## 運用

```sh
# 再起動
docker compose restart

# ログ確認
docker compose logs -f xsh-mcp
docker compose logs -f cloudflared
docker compose logs -f xsh-worker   # worker profileを使う場合

# 停止
docker compose down

# 更新
docker compose pull
docker compose up -d --build
```

XのCookieが失効した場合は `.env` を更新して `docker compose up -d` を実行してください。

## 注意

- `.env` にはXアカウントを操作できる強い認証情報が入ります。Gitへコミットしないでください
- マシンがスリープ・停止・ネットワーク切断するとMCPとworkerも使えません
- workerのstateとNDJSONには通知本文などが入ります。volumeの保管場所とバックアップ方針を決めてください
- Tunnel tokenも公開先を作れる強い認証情報です。`.env` の権限は `600` にしてください
- `mcp-proxy` は `/mcp` (Streamable HTTP) と `/sse` (legacy SSE) を公開しますが、Cloudflare MCP Portalには `/mcp` を登録してください
