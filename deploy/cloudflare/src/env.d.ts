declare namespace Cloudflare {
  interface Env {
    OAUTH_KV: KVNamespace;
    XSH_CONTAINER: DurableObjectNamespace;
    MCP_RESOURCE: string;
    X_AUTH_TOKEN: string;
    X_CT0: string;
    ACCESS_CLIENT_ID: string;
    ACCESS_CLIENT_SECRET: string;
    ACCESS_TOKEN_URL: string;
    ACCESS_AUTHORIZATION_URL: string;
    ACCESS_JWKS_URL: string;
    COOKIE_ENCRYPTION_KEY: string;
  }
}

interface Env extends Cloudflare.Env {}
