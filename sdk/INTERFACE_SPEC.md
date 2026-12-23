# GGID SDK 统一接口规范

所有语言 SDK 必须实现以下接口，保持功能对齐。

## 1. 认证 (Authentication)

### 1.1 JWT 验证
```
verifyToken(token) → Claims { user_id, tenant_id, roles, scope, exp }
```

### 1.2 OAuth/OIDC
```
getDiscovery() → { issuer, authorization_endpoint, token_endpoint, jwks_uri, userinfo_endpoint }
getJWKS() → { keys: [...] }
exchangeCode(code, redirectUri, clientId, clientSecret) → { access_token, refresh_token, id_token, expires_in }
refreshToken(refreshToken, clientId, clientSecret) → { access_token, refresh_token, expires_in }
getUserInfo(accessToken) → { sub, name, email, roles }
revokeToken(token, clientId, clientSecret) → void
```

### 1.3 客户端认证（原生 App 终端用户登录）

面向终端用户的 SDK（目前为 Swift `GGIDClient` 与 React Native `@ggid/react-native`，其余语言待实现）必须实现以下接口。
与 1.2 的区别：这里是以用户身份登录并管理会话，而不是替客户端交换令牌。

```
signIn(username, password) →
    | signedIn(Session{ accessToken, refreshToken?, idToken?, expiresAt, idTokenClaims? })
    | mfaRequired(MFAChallenge{ username, enrollmentRequired, methods })
    | consentRequired(ConsentRequest{ consentURL, clientID, clientName, requestedScopes })
    | passwordChangeRequired(userID)
verifyMFA(challenge, code) → SignInResult          // 原登录请求 + mfa_code
approveConsent(consent) → Session                  // GET consentURL 后用 code 换令牌
signUp(username, email, password) → userId          // POST /api/v1/auth/register
validSession() → Session                           // 剩余 < 60s 时自动刷新，并发只刷新一次
refresh() → Session                                // 刷新令牌轮换，旧令牌失效
userProfile() → { subject, tenantID, name?, email?, emailVerified?, preferredUsername? }
signOut() → { accessTokenRevoked, refreshTokenRevoked, allRevoked }   // 不抛异常
revoke(token, type) → bool                         // POST /oauth/revoke
currentSession() → Session? / clearSession()

// 社交 / 联合登录（Sign in with Apple、Google、企业 SSO）：需要浏览器，按租户配置按需渲染
socialConnectors() → [SocialConnector{ id, name, provider, icon?, native? }]   // GET /api/v1/auth/social/connectors
socialConnectors(clientID:) → [SocialConnector]   // 同上，带 client_id：每项的 native 表示这个 client 能否用系统面板登录（apple 专用）；不带 client 时字段缺失，读作 false
signIn(with: connector, session: WebAuthenticationSession?) → Session   // 系统浏览器页（ASWebAuthenticationSession）或应用自带浏览器
Session.signInProvider: String?                 // 会话来源，如 "apple" / "google"
WebAuthenticationSession.start(url, callbackURLScheme) async throws → URL   // 协议注入

// Sign in with Apple（系统面板）首次登录的账号选择：POST /api/v1/auth/social/provision {state, action}，之后的续接（authorize → code → PKCE 换令牌）与 create 相同
resolveAccountChoice(choice, action) → AppleSignInOutcome     // action: .create | .bind(username, password, mfaCode?) | .adoptAnonymous(bearer)
AccountChoiceAction.adoptAnonymous(bearer)                    // bearer 为匿名用户的 access token，放在 Authorization 头；匿名登录 POST /api/v1/auth/anonymous 由 App 直接调用，SDK 不封装
```

`auth_ticket` 一次性（OAuth 服务以原子 GETDEL 消费），有效期 **60 秒**（`service.AuthTicketTTL`）。
这是面向原生客户端的对外契约（Veridica iOS/macOS 原生登录与各语言 SDK 共用）：路径、字段与有效期如需变更需提前公告。

登录方式（`flow`，构造时指定）：

| 方式 | 请求 | 令牌 | 适用条件 |
|---|---|---|---|
| `authorizationCode(redirectURI)` | `POST /api/v1/auth/verify` 取 `auth_ticket` → `GET /oauth/authorize`（ticket + PKCE S256，读取 302 的 code）→ `POST /oauth/token` | access / refresh / id_token | 客户端拥有 `authorization_code` + `refresh_token` 授权（原生 App 默认） |
| `passwordGrant` | `POST /oauth/token` `grant_type=password` | access / refresh | 客户端额外拥有 `password` 授权 |
| `social(connector)` | `GET /api/v1/auth/social/{provider}?redirect_uri=&tenant_id=` → 提供方页面 → 回调 `redirect_uri#access_token=…&provider=…` | access | 租户已配置该连接器；应用注册了自定义 scheme 的 `socialRedirectURI` |

社交登录的选项只渲染租户启用的连接器（`socialConnectors()`），Apple 仅在 Apple 平台提供；企业连接器需要租户的 IdP / SCIM 配置，SDK 不负责配置。

错误模型为类型化枚举（不是 HTTP 状态码或字符串匹配）：
`invalidCredentials(remainingAttempts)`、`rateLimited(retryAfter)`、`accountLocked(retryAfter)`、`invalidMFACode`、
`authTicketRejected`、`alreadyExists`、`weakPassword`、`registrationDisabled`、`emailDomainNotAllowed`、
`passwordGrant`（客户端未开通该授权）、`clientRejected`、`sessionExpired`、`invalidState`、`network`、`storage`、
`invalidResponse`、`serverError(status, requestID)`、`socialSignInUnavailable`、`socialSignInCancelled`、`socialSignInFailed(code, description)`。

`signIn` / `verifyMFA` 的**稳定错误码**（各 SDK 的 `code` 字符串一致，Swift 为对应的类型化 case；"自动化处理"一列是模拟器测试与无人值守登录必须实现的分支）：

| 稳定码 | 服务端答案 | Swift | React Native | 自动化处理 |
|---|---|---|---|---|
| `mfa_required` | `403` "MFA required"（密码已正确） | `.mfaRequired(MFAChallenge)` → `verifyMFA(_:code:)`；code 被拒为 `invalidMFACode` | `code: 'mfa_required'`，`mfaChallenge` → `verifyMFA(challenge, code)`；code 被拒再次返回同一码（401） | 收到即向账号要 code，再调 `verifyMFA`（同一 challenge 可重试） |
| `consent_required` | `200 {status: "consent_required", consent_url}` | `.consentRequired(ConsentRequest)` → `approveConsent` | `code: 'consent_required'`，`consent` → `approveConsent(consent)`；`automaticallyApproveConsent: true` 时 SDK 自动跟进 | 账号在该 client 的首次授权且请求了 `offline_access` 时出现一次：`approveConsent` 一次，服务端记住 |
| `password_change_required` | `200 {must_change_password: true, user_id}` | `.passwordChangeRequired(userID)` | `code: 'password_change_required'`，`userId` | 转到改密流程，不建立会话 |
| `auth_ticket_rejected` | authorize 未认票据（回到登录页 / 302 无 code），或 code 在 token 端被拒 | `.ticketRejected` → `GGIDError.authTicketRejected` | `code: 'auth_ticket_rejected'` | 票据过期或被拒：重新 `verify`，不要重试 authorize |
| `email_not_verified` | `403 {error: "email verification required", code: "email_verification_required"}` | 现为 `invalidRequest(description:)` | `code: 'email_not_verified'` | 邮箱未验证，不能登录 |
| `invalid_credentials` | `401 {error: "invalid credentials", remaining_attempts}` | `GGIDError.invalidCredentials(remainingAttempts:)` | `code: 'invalid_credentials'`，`remainingAttempts` | 密码错误；锁定后为 `account_locked`（`423 {retry_after}`） |

会话存储必须是可替换的（协议注入），默认 Keychain；同一设备上多个客户端 / 租户的会话互相隔离。

## 2. RBAC 授权 (Role-Based Access Control)

### 2.1 权限检查
```
checkPermission(token, resource, action) → { allowed: bool, reason: string }
```
调用 `GET /api/v1/policies/check?resource={resource}&action={action}`

### 2.2 角色管理
```
assignRole(userId, roleId) → void
revokeRole(userId, roleId) → void
getUserRoles(userId) → [{ id, key, name }]
listRoles() → [{ id, key, name, permissions }]
```

### 2.3 权限树
```
listPermissions() → [{ resource, actions: [...], description }]
```
调用 `GET /api/v1/policies/permissions/tree`

## 3. ABAC 授权 (Attribute-Based Access Control)

### 3.1 策略评估
```
checkPolicy(request: {
  action: string,
  resource: string,
  subject: { user_id, roles, attributes },
  conditions: [{ field, operator, value }],
  tenant_id: string
}) → { allowed: bool, matched_rules: [...], reason: string }
```
调用 `POST /api/v1/policies/abac/evaluate`

### 3.2 ABAC 条件评估
```
evaluateABAC(request: {
  action: string,
  resource: string,
  conditions: [{ field, operator, value }]
}) → { matched: bool, matched_rules: [...] }
```

## 4. HTTP 中间件

### 4.1 认证中间件
```go
// 每种语言提供框架集成:
// Go:       func AuthMiddleware(next http.Handler) http.Handler
// Node.js:  function authMiddleware(req, res, next)
// Java:     implements HandlerInterceptor
// Python:   @requires_auth decorator
```

### 4.2 权限中间件
```go
// 每种语言提供:
// Go:       func RequirePermission(resource, action string) func(http.Handler) http.Handler
// Node.js:  function requirePermission(resource, action) => (req, res, next)
// Java:     @RequirePermission(resource="products", action="delete")
// Python:   @requires_permission("products", "delete")
```

## 5. 语言支持矩阵

| 功能 | Go | Node.js | Java | Python | Swift |
|------|-----|---------|------|--------|-------|
| JWT 验证 | ✅ | ✅ | ✅ | TODO | TODO |
| OAuth/OIDC | ✅ | ✅ | ✅ | TODO | 部分（客户端登录，见 1.3） |
| 客户端认证：登录 / MFA / 注册 | - | - | - | - | ✅ |
| 客户端认证：刷新 / 登出 / 用户信息 | - | - | - | - | ✅ |
| 客户端认证：社交 / 联合登录 | - | - | - | - | ✅ |
| 现成的 SwiftUI 登录界面（主题、多语言） | - | - | - | - | ✅ `sdk/swift-ui` |
| CheckPermission | ✅ | TODO | TODO | TODO | TODO |
| CheckPolicy (ABAC) | ✅ | TODO | TODO | TODO |
| AssignRole/RevokeRole | ✅ | TODO | TODO | TODO |
| GetUserRoles | ✅ | TODO | TODO | TODO |
| ListPermissions | ✅ | TODO | TODO | TODO |
| EvaluateABAC | ✅ | TODO | TODO | TODO |
| HTTP 中间件 | ✅ | TODO | TODO | TODO | TODO |
| 权限中间件 | TODO | TODO | TODO | TODO | TODO |

Swift SDK 分两个包：`sdk/swift`（`GGIDClient` / `GGIDTheme`，SwiftPM，Swift 6 严格并发，iOS 15+ / macOS 13+）与 `sdk/swift-ui`（`GGIDClientUI` 现成界面，iOS 17+ / macOS 15+），说明见各自的 `README.md`。
