# ADR 0001: X監視はAIポーリングではなく常駐workerに寄せる

- 日付: 2026-12-03
- 状態: Accepted

## コンテキスト

xsh MCPをAIから直接叩くと、タイムラインや通知の生データが毎回AIのコンテキストに入る。新着がない確認だけでもトークンを消費し、同じ投稿を繰り返し読むこともある。監視用途では、AIではなく常駐プロセスがXをポーリングし、AIや下流処理には差分だけを渡したい。

## 決定

xsh本体に `xsh worker` を追加する。workerは1つのsource（`feed` / `search` / `user` / `notifications`）を定期ポーリングし、次を行う。

- 永続化したstateで再起動後もIDベースの重複排除を継続する
- 全イベントをNDJSONファイルへ追記する
- 保持件数を制限したin-memory cacheを `/events?since=<seq>` と `/digest` で返す
- ネットワークやrate limitの一時失敗で即終了せず、次回pollで再試行する

Cloudflare Tunnel構成では `xsh-worker` をoptional profileのcontainerとして起動し、worker APIはcontainer network内にだけ公開する。外部から使う場合はCloudflare Accessで保護したhostnameを別途割り当てる。

## 却下した案

- **AIがMCP read toolを定期ポーリングする案**: 実装は simplest だが、生データと重複分が毎回モデルのコンテキストに入り、トークン効率が悪い。
- **Python sidecarを別実装にする案**: 迅速に書ける一方、xsh実行・認証・再試行の責務がsidecarに分散し、containerにもPython runtimeが必要になる。xshはGo製で `stream` 相当の取得処理を既に持つため、本体へ実装した方が配布と保守が単純になる。
- **webhookだけにする案**: 完全なevent-drivenに近いが、下流障害時の再取得や後からのdigest確認が難しい。NDJSONとHTTP delta APIを先に持ち、webhookは必要になった時点で追加する。
- **worker APIを認証なしで公開する案**: 通知や投稿内容を含むため採用しない。container network内、またはCloudflare Access保護下に限定する。

## 影響

- AIはXを直接ポーリングせず、`/digest` または `/events?since=<seq>` の差分だけを読める。
- Xへのポーリング自体は残るが、AIのコンテキストとトークン消費からは切り離される。
- stateとNDJSONには通知本文などが入るため、private permissionsとvolume管理が必要になる。
- MCPは対話的なread/writeには引き続き使い、監視の定期取得には使わない。
