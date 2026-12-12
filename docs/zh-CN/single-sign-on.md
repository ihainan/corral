<!-- i18n-source: docs/single-sign-on.md sha256:96ef9ef9c495 -->
[English](../single-sign-on.md) | **简体中文**

# 单点登录

本文档介绍如何在 Corral 中配置 OpenID Connect（OIDC）单点登录、身份识别与用户组映射以及登出行为，并提供 Keycloak 与 Google Workspace 的配置示例。

Corral 支持对接任意标准 OpenID Connect 身份提供商（Keycloak、Authentik、Authelia、Microsoft Entra ID、Okta、Google 等），可与本地密码登录并存或完全替代密码登录。

## 行为说明

- **协议与校验。** Corral 以机密客户端（confidential client）身份使用带 PKCE（`S256`）、`state` 与 `nonce` 的授权码流程（Authorization Code flow）。ID Token 签名依据身份提供商发布的 JWKS 公钥进行验签（遇到未知密钥 ID 时自动重新拉取），且仅接受非对称签名算法（绝不接受 `none` 或 `HS*`）。签发方（issuer）、受众（audience 及 authorized party）、过期时间、签发时间与 `nonce` 均会严格校验。身份提供商令牌不落盘保存。
- **身份识别与账户关联。** 用户由身份提供商的签发方与主体标识（`sub`）唯一确定，绝不以邮箱或用户名作为依据（身份提供商可能允许用户更改邮箱或用户名）。首次单点登录会创建一个无密码账户，其用户名取自 `preferred_username`（缺失时回退至邮箱）；若该用户名已被占用，则自动追加 `-2`、`-3` 等后缀，避免接管已有账户。已有本地账户不会按邮箱自动关联：已登录用户需在**设置 → 账户与安全 → 单点登录**中手动关联，关联后原密码仍可使用。未设置密码的账户不能解除单点登录关联（如需停用请直接停用该账户，或先为其设置密码）。
- **访问控制、用户组、邮箱域名与角色。** 可通过 `CORRAL_OIDC_ALLOWED_GROUPS` 与/或 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` 限制允许登录的范围。两者同时配置时，用户必须同时满足两项条件。
  - `CORRAL_OIDC_ALLOWED_GROUPS` 要求用户至少属于列表中的一个用户组。
  - `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` 要求 ID Token 中包含 `email_verified: true`，且 `email` 所属域名匹配逗号分隔的域名列表（不区分大小写）。不带前导点的域名（如 `example.com`）仅匹配 `example.com` 本身（不含子域名）；带前导点的条目（如 `.example.com`）同时匹配 `example.com` 及其任意子域名（如 `sub.example.com`）。对于不下发用户组声明的公共身份提供商（如 Google 或 GitLab.com），**必须**配置 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` 以将访问限制在组织内部。
  - **新账户的安全默认策略。** 当 `CORRAL_OIDC_ALLOWED_GROUPS` 与 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` 均未设置时，Corral 会在启动时记录警告，并将首次通过单点登录创建的新账户置于停用的**待启用**状态（同时写入 `auth.sso.pending` 审计记录）。已有已启用账户不受影响。管理员可在**用户**页面查看待启用账户并一键启用。如需在无允许列表的情况下允许直接自助注册，需显式设置 `CORRAL_OIDC_OPEN_SIGNUP=true`。
  - 当设置了 `CORRAL_OIDC_ADMIN_GROUPS` 时，每次单点登录都会依据用户组成员关系决定管理员权限（若用户移出这些组则会撤销其管理员身份，但不会降级最后一位管理员）。已在 Corral 中停用的账户无论身份提供商状态如何均无法登录。单点登录会跳过 Corral 自身的两步验证（TOTP），因为多因素认证已由身份提供商负责；同一账户使用本地密码登录时仍会要求两步验证。
- **退出登录。** Corral 支持 OpenID Connect **后端通道登出（back-channel logout）**。在身份提供商处注册 `https://<你的-corral>/api/auth/oidc/backchannel` 后，当用户在身份提供商登出或管理员终止其会话时，Corral 会终止由单点登录创建的会话（保留本地密码创建的会话）。启用 `CORRAL_OIDC_END_SESSION=true` 后，从 Corral 退出登录时若身份提供商声明了 `end_session_endpoint`，还会跳转至该端点完成登出。
- **多域名。** 通过 `CORRAL_PUBLIC_URL` 与 `CORRAL_EXTRA_URLS` 配置的每个来源都在各自域名下独立完成登录。请将每个来源对应的 `https://<来源>/api/auth/oidc/callback` 注册为有效回调 URI（如启用 `end_session`，还需将 `https://<来源>/login` 注册为登出后回调 URI）。端口转发与 VS Code 仍统一经由 `CORRAL_PUBLIC_URL` 鉴权。
- **保留应急恢复入口与首次初始化。** 设置 `CORRAL_LOCAL_LOGIN=off` 会对所有人（包括管理员）禁用本地密码登录；若身份提供商不可达或配置有误，将无人能够登录。首次部署即启用 `CORRAL_LOCAL_LOGIN=off` 时，一次性初始化链接会引导通过单点登录创建首个管理员账户（`POST /api/setup/oidc`），避免创建出无法登录的密码账户。设置 `CORRAL_LOCAL_LOGIN=admins` 可为管理员保留本地密码登录作为兜底；此时仅允许为可以使用密码登录的角色创建密码账户或邀请链接（且针对已禁角色的旧邀请也无法兑换）。每个浏览器会话都会记录创建方式（`password` 或 `oidc`）：收紧 `CORRAL_LOCAL_LOGIN` 或取消管理员身份会立即使此前签发的密码会话失效，同时保持单点登录会话有效。
- **故障排查。** 每次单点登录或账户关联失败时，Corral 会在服务端记录包含底层原因的警告日志，并在**管理 → 系统设置**页面展示最近一次失败原因与脱敏详情，同时浏览器跳转参数仍仅携带固定原因码。所有 `auth.sso.*` 事件均归入审计日志及 CSV 导出的**账户与权限**分类。

## 环境变量

全部 `CORRAL_OIDC_*` 与 `CORRAL_LOCAL_LOGIN` 变量、默认值与校验规则请参阅[配置参考](configuration.md#单点登录)。

## 示例：Keycloak

1. 在 Keycloak realm 中进入 **Clients -> Create client**：将 client type 设为 **OpenID Connect**，client ID 设为 `corral`。
2. 在 **Capability config** 下启用 **Client authentication**（机密客户端）与 **Standard flow**；关闭 **Direct access grants** 与 **Implicit flow**。
3. 在 **Login settings** 下配置：
   - **Valid redirect URIs**：`https://ssh.example.com/api/auth/oidc/callback`
   - **Valid post logout redirect URIs**：`https://ssh.example.com/login`
   - **Web origins**：`https://ssh.example.com`

   请为 `CORRAL_PUBLIC_URL` 以及 `CORRAL_EXTRA_URLS` 中的每一个来源分别添加条目，因为登录与登出会返回发起操作时的域名。
4. 在 **Advanced -> Advanced settings** 下，将 **Proof Key for Code Exchange Code Challenge Method** 设为 `S256`。
5. 在 **Logout settings** 下关闭 **Front channel logout**，将 **Backchannel logout URL** 设为 `https://ssh.example.com/api/auth/oidc/backchannel`，并启用 **Backchannel logout session required**。
6. 在 **Client scopes -> corral-dedicated -> Add mapper -> By configuration -> Group Membership** 中新建名为 `groups` 的 mapper：将 **Token Claim Name** 设为 `groups`，关闭 **Full group path**，开启 **Add to ID token**。
7. 在 **Credentials** 下复制 **Client secret**。

在 Corral 中配置如下环境变量：

```sh
CORRAL_OIDC_ISSUER=https://id.example.com/realms/example
CORRAL_OIDC_CLIENT_ID=corral
CORRAL_OIDC_CLIENT_SECRET_FILE=/run/secrets/corral-oidc
CORRAL_OIDC_ALLOWED_GROUPS=corral-users,corral-admins
CORRAL_OIDC_ADMIN_GROUPS=corral-admins
CORRAL_LOCAL_LOGIN=admins
```

若 Keycloak 中启用了 **Full group path**，用户组名会带有前导斜杠（例如 `/corral-users`），在 `CORRAL_OIDC_ALLOWED_GROUPS` 与 `CORRAL_OIDC_ADMIN_GROUPS` 中也必须按该格式填写。

由于 Corral 不保留 ID Token，启用 `CORRAL_OIDC_END_SESSION=true` 后，Keycloak 在登出前会显示确认页面。

## 示例：Google Workspace

Google 不会在 ID Token 中下发用户组声明，因此必须使用 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS` 按已验证邮箱域名限制访问：

```sh
CORRAL_OIDC_ISSUER=https://accounts.google.com
CORRAL_OIDC_CLIENT_ID=<client-id>.apps.googleusercontent.com
CORRAL_OIDC_CLIENT_SECRET_FILE=/run/secrets/corral-oidc
CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS=example.com
CORRAL_LOCAL_LOGIN=admins
```

如需同时允许 `example.com` 及 `eng.example.com` 等子域名，请改用 `.example.com`。若未配置 `CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS`（或 `CORRAL_OIDC_ALLOWED_GROUPS`），新登录的 Google 账户将默认处于停用状态，须由管理员启用后方可使用。
