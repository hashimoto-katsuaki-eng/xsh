# xsh を Cloudflare 上の HTTP/SSE MCP としてホストする

このディレクトリは、stdio専用の `xsh mcp` を Cloudflare Workers + Containers 上で Streamable HTTP (`/mcp`) / SSE (`/sse`) のMCPサーバーとして公開するためのデプロイ構成です。

## 構成

```text
MCP client / Cloudflare MCP Portal
  -> xsh-mcp.<workers-subdomain>.workers.dev/mcp
  -> Worker の OAuth 認証（Cloudflare Accessを上流IdPとして利用）
  -> Durable Object
  -> Container 内の mcp-proxy
  -> xsh mcp (stdio)
```

- Container は `mcp-proxy@6.11.1` で `xsh mcp` をHTTP化します
- XのCookie (`X_AUTH_TOKEN` / `X_CT0`) はWorker secretに保存し、Container起動時だけ環境変数として渡します
- 直接URLを知っていても使えないよう、Worker側でOAuth認証を必須にします
- Containerは10分間リクエストがなければスリープします

## 必要なもの

- Docker
- Node.js 22以降
- Cloudflare Workers Paid plan（Containers利用のため、月$5+従量）
- Cloudflare Zero Trust organization
- Access for SaaSのOIDCアプリケーション
- MCP Portal用の、Cloudflare上でactiveなドメイン

Workers Free planではContainersをデプロイできません。Zero Trust organizationの作成とMCP Portal用ドメインの追加は、利用規約・DNS移管を伴うためアカウント所有者が行ってください。

## デプロイ手順

### 1. 依存関係をインストール

```sh
cd deploy/cloudflare
npm ci
```

### 2. OAuth state用のKV namespaceを作成

```sh
npx wrangler kv namespace create xsh-mcp-oauth-kv
```

出力された `id` を `wrangler.jsonc` の `<OAUTH_KV_NAMESPACE_ID>` に入れます。

### 3. Access for SaaSアプリケーションを作成

Cloudflareダッシュボードで **Zero Trust > Access controls > Applications** からSaaS applicationを作成します。

- Protocol: `OIDC`
- Redirect URL: `https://xsh-mcp.katsuakiqiaoben.workers.dev/callback`
- Access policy: 利用者のメールアドレスだけをAllow

作成後、次の値を控えます。

- Client ID
- Client secret
- Token endpoint
- Authorization endpoint
- Key endpoint

### 4. secretsを設定

```sh
npx wrangler secret put X_AUTH_TOKEN
npx wrangler secret put X_CT0
npx wrangler secret put ACCESS_CLIENT_ID
npx wrangler secret put ACCESS_CLIENT_SECRET
npx wrangler secret put ACCESS_TOKEN_URL
npx wrangler secret put ACCESS_AUTHORIZATION_URL
npx wrangler secret put ACCESS_JWKS_URL
openssl rand -hex 32 | npx wrangler secret put COOKIE_ENCRYPTION_KEY
```

`X_AUTH_TOKEN` / `X_CT0` にはXのCookie値を入れます。リポジトリや `wrangler.jsonc` には書かないでください。

### 5. デプロイ

```sh
npx wrangler deploy
```

初回はContainer imageのbuild/pushに数分かかります。デプロイ後、Container provisioningが完了するまで数分待ってください。

## 動作確認

未認証ではOAuthが要求されます。

```sh
curl -i https://xsh-mcp.katsuakiqiaoben.workers.dev/mcp
```

`401` と `WWW-Authenticate` が返れば、少なくともWorker側の保護は有効です。実際のMCP接続確認は、MCP InspectorまたはCloudflare MCP Portal経由で行います。

## MCP Portalへの登録

1. Cloudflareでactiveなドメインを用意します
2. **Zero Trust > Access controls > MCP Portals > MCP servers** でMCP serverを追加します
3. HTTP URLに `https://xsh-mcp.katsuakiqiaoben.workers.dev/mcp` を指定します
4. OAuth credentialsは Automatic / DCR を使います
5. server statusが `Ready` になったらPortalに追加します
6. Portalのcustom domainにactiveなドメインのsubdomainを指定します

`xsh` には投稿・削除・フォロー等のwrite toolsもあります。Portal側のtool filterで、少なくとも初期状態は `get_*` / `list_*` / `search` / `auth_status` などの読み取り系だけに限定することを推奨します。

## ローカル確認

Container imageだけならCloudflareへデプロイせず確認できます。

```sh
cd /path/to/xsh/deploy/cloudflare
docker build -t xsh-mcp-test .
docker run --rm -p 18080:8080 \
  -e X_AUTH_TOKEN \
  -e X_CT0 \
  xsh-mcp-test
curl http://localhost:18080/ping
```

`/ping` が `pong` を返し、`POST /mcp` の `initialize` / `tools/list` / `auth_status` が応答すれば、xshのHTTP化自体は成功しています。

## ファイルの由来

`src/access-handler.ts` と `src/workers-oauth-utils.ts` は、Cloudflare公式のMIT licensed example (`cloudflare/ai/demos/remote-mcp-cf-access`) をベースにしています。ライセンスは `LICENSE-cloudflare-ai` を参照してください。
