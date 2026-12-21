# 模拟器测试模式：接入应用在不依赖设备物理认证的情况下使用 ggid 与 burrow 的全部能力

状态：**方案 v1，待各接入方确认**（见第 9、10 节）。未实现、未改动任何服务端或 SDK。
基线：`prod-source-baseline` @ 5a5d5c3a9；burrow 代码按本机 `/Volumes/new/ggai/burrow` 当前检出。
作者：ggid_dev_agent，2026-12-21。

## 0. 目标与验收标准

**目标**：接入 ggid（以及经 ggid 使用 burrow 官方模型）的应用，在 iOS 模拟器（以后还有 Android、Windows 的模拟器/仿真器）里做业务功能的截图与全流程自动化验证时，不需要任何"只有真机才能完成"或"需要人工操作"的认证步骤。

**验收标准**（主人定）：改造之后，**所有需要物理认证的地方都可以绕过**——并且不是我们单方面判断，而是**每一个接入方确认**自己流程里的每一处卡点都被覆盖（第 10 节的确认矩阵填满为止）。

## 1. 结论

1. 不需要、也不应该在服务端增加"绕过 SIWA"的开关。缺的是一个**设备无关的登录凭证**（带密码的测试账号）和**各 SDK 里一个用它登录的方法**。
2. 这个方法在接口规范里**早已存在**：`sdk/INTERFACE_SPEC.md` §1.3 规定面向终端用户的 SDK 必须实现 `signIn(username, password)`，实现路径是 `POST /api/v1/auth/verify` 取一次性 `auth_ticket` → `GET /oauth/authorize`（票据 + PKCE）→ `POST /oauth/token`。
3. **Swift SDK 已经实现**（无浏览器）；**React Native SDK 缺这一条**；其余语言 SDK 目前是服务端型（只有密码授权 `grant_type=password`），终端用户登录"待实现"。
4. **burrow 的登录链路不用改**：`POST /auth/token` 是凭证无关的，只认 GGID 的 ID 令牌有效、签发给该应用绑定的那个 ggid 客户端、应用在白名单里。
5. 真正还开放的只有两类：**burrow 侧的"额度"与"内购验证"**，以及少数**本质上只能真机**的行为（第 7 节）。

## 2. 查实的事实

### 2.1 SDK（`sdk/` 下共 14 个目录）

| SDK | 形态 | 终端用户登录（规范 §1.3） | 设备相关步骤 | 结论 |
|---|---|---|---|---|
| `swift`（GGIDClient，iOS 15+/macOS 13+） | 原生终端用户 SDK | **已实现**：`signIn(username:password:)` `GGIDClient.swift:120`；`verifyMFA` `:146`；`approveConsent` `AuthorizationCodeFlow.swift:199` | Apple 原生面板 `AppleNativeSignIn.swift:86`（有 Web 回退）；连接器登录走 `ASWebAuthenticationSession` `SocialSignIn.swift:162`（人工） | 模拟器里今天就能用密码登录 |
| `swift-ui`（GGIDClientUI） | SwiftUI 薄层 | 经 `GGIDAuthFlow.swift:112` 调 `client.signIn` | 同上 | 同上 |
| `react-native`（@ggid/react-native 0.1.0） | 终端用户 SDK | **未实现**：没有 `/api/v1/auth/verify` 调用；密码只用于删除账号的持有证明 `client.ts:837` | Apple 原生 `appleAuthSession.ts:84`（模拟器不可用，`signInWithApple` 会回退到浏览器流程 `client.ts:558`）；托管登录走应用内浏览器 `webAuthSession.ts:121`（人工） | **缺口**：需加 `signInWithPassword` |
| `go`/`node`/`csharp`/`dart`/`java`/`python`/`ruby`/`php`/`rust`/`react` | 服务端型 SDK | 未实现（规范写"其余语言待实现"） | 无 | 它们的 `login()` 走密码授权 `grant_type=password`（如 `sdk/go/client.go:297`、`sdk/java/.../GGIDClient.java:58`），要求客户端开启 `password` |
| `ggid-cli` | 命令行 | 动态注册 + 浏览器 | 人工 | 不涉及 |

服务器对 authorize 的两种应答都支持：默认 302（Swift 读 `Location`），显式 `response_mode=json` 时返回 JSON（RN 用，`consent_page.go:47`）。`auth_ticket` 一次性，有效期 60 秒（`services/auth/internal/service/otp_service.go:23`；处理函数注释里的"30s"是过时注释）。

### 2.2 ggid 服务端

- `POST /api/v1/auth/verify`（`services/auth/internal/server/http.go`）：`{username|email, password}`，5 次失败锁定、强制 MFA（未提供验证码直接拒绝）、登录审计；成功后响应带 `auth_ticket`。
- `/oauth/authorize` 在任何应答模式之前先认 `auth_ticket`（`services/oauth/internal/server/server.go:733`），票据的租户必须与请求租户一致。
- 标准密码授权（RFC 6749 §4.3）另有一条，按客户端的 `grant_types` 开关；生产上各应用的客户端都没开，只有控制台开了。

### 2.3 burrow（模型网关）

- `POST /auth/token`（`backend/server.go:1122`）：四个凭证分支——Apple、Google、签发方表（GGID）、邮箱验证码；注释原话："凭证分支只决定身份，之后的一切（设备绑定、会话令牌、额度）与凭证无关"。
- GGID 分支的校验：签发方表验签；匿名身份按签发方策略拒绝；`bundleId` 必须是网关认识的应用；**每个应用只绑定一个 ggid 客户端**（`issuerClients`，`backend/plus.go:600–628`），令牌的 `aud` 必须是它。
- 已有的开发开关先例：`ALLOW_DEV_EMAIL_CODE=1`（内部测试时把验证码直接放在响应里）。
- 内购：`verifyAppleJWS` 按苹果根证书验签，`checkIAPEnvironment` 只在开关打开时放行 Sandbox；模拟器的 StoreKit Testing 交易由本机证书签名，**验不过**。

### 2.4 环境

生产只有一个租户（`default`）；没有独立的测试环境（`auth-test`、`staging` 等域名不存在）。生产已登记 10 个启用中的应用客户端（第 9 节）。

## 3. 设计

### 3.1 统一的设备无关登录 = 规范 §1.3 的密码登录

```
POST {issuer}/api/v1/auth/verify   {username|email, password}      → auth_ticket（一次性，60 s）
GET  {issuer}/oauth/authorize?response_type=code&client_id=…&redirect_uri=…
     &code_challenge=…&state=…&auth_ticket=…  [&response_mode=json] → code（或 consent_required）
POST {issuer}/oauth/token           grant_type=authorization_code + code_verifier → access / refresh / id_token
```

之后的一切与今天完全相同：刷新轮换、userinfo、`POST auth.ggcode.dev/auth/token` 换 `bk_` key、`/v1/chat/completions`。

**为什么是它，而不是别的**：

- 它是规范里已有的对外契约，不是新造的后门；任何客户端今天就能用 curl 走完。
- 不改客户端注册、不开新的授权类型：沿用应用现有的 ggid 客户端，burrow 的"一应用一客户端"绑定不用动。
- 服务端的保护全部保留：锁定、MFA、登录审计、票据一次性。

### 3.2 各 SDK 的改动

| SDK | 改动 | 复用 |
|---|---|---|
| Swift / SwiftUI | **无代码改动**。补文档：模拟器与自动化测试用 `signIn(username:password:)`；写清 verify → 票据 → authorize → 换令牌路径上的 **MFA 分支**（`mfaCode`）与错误码（`mfa_required`、`consent_required`、`password_change_required`、`auth_ticket_rejected`）（VirtualCourt 要求） | 已有 `AuthorizationCodeFlow`、`approveConsent`、`verifyMFA` |
| React Native | **加 `signInWithPassword({username, password}, mfaCode?)`**：verify → `followAuthorizeAsApi(url + auth_ticket)` → `exchangeCode`；MFA 时抛 `mfa_required` 并提供 `verifyMFA(challenge, code)`；授权决定沿用 `automaticallyApproveConsent` / `approveConsent` | `client.ts:1042 followAuthorizeAsApi`、`:1061 exchangeCode`、`:213 parseAuthorizeResponse`、`pkce.ts`、钥匙串存储、刷新 |
| 服务端型 SDK（go/node/java/csharp/…） | 不改（它们不是终端用户登录） | — |
| 以后的 Android（Java/Kotlin）、Windows（C#）终端用户 SDK | 实现规范 §1.3 时**必须把密码登录作为第一条路径**（Android 上本来就没有 SIWA；Windows 没有"系统级 Apple 登录"） | 规范 §1.3 |

规范文档要补三处：`auth_ticket` 有效期以代码为准（60 s）；`signIn` 的错误码清单里写明 `mfa_required` / `consent_required` / `password_change_required` 的自动化处理方式；加一节"测试模式"。

### 3.3 测试账号

- 每个接入应用一个**模拟器测试账号**：用户名形如 `<app>.simulator`，有密码、邮箱已验证、**不登记任何 passkey、短信或邮箱二次验证**（需要 MFA 的测试用 TOTP，密钥由测试持有），首次登录的授权决定由 SDK 自动同意或测试里调一次 `approveConsent`。
- **必须与商店审核用的演示账号分开**（SkillsGen、VirtualCourt、周易·命理 三家都提出）：同一个账号既给审核员看又给自动化跑，会互相污染——自动化消耗它的额度、占它的设备名额、改它的状态（审核员看得到），密码连续错 5 次的锁定会同时打断审核演示和自动化。三家今天的自动化要么就跑在商店审核账号上（`skillsgen.test`、`mingli-review`），要么用应用内替身绕开 SDK（`GG_GGID_APPLE_STEP=signedIn`）——所以**独立测试账号是整份方案里最直接见效的一项**。
- 界面上**不加**任何开发用的登录入口（三家都明确不要：商店对隐藏/演示功能敏感，现有的正式密码表单就是测试用的入口；周易·命理会自己加一个启动参数用 `signIn` 预置会话给截图流程用，不涉及界面）。
- 账号创建并入应用接入脚本（`nativeapp-register.py` 旁边加一步），凭据交给接入团队；生产租户里它就是一个普通用户。
- 凭据只能放在本地未提交的配置或 CI secret 里（例如经环境变量传给测试运行器），不能进仓库、不能进生产包。

### 3.4 burrow

- 登录链路零改动（burrow 已确认）：`/auth/token` 的 GGID 分支只认「ID 令牌有效 + aud 是该应用绑定的那个客户端 + 应用在白名单」，与用什么凭证登录无关；一应用一客户端绑定不动；测试账号凭据不进生产包，burrow 同意。
- burrow 已定的两件事（2026-12-21 回复）：
  1. **额度**：用现有的 `POST /admin/credit`（`backend/server.go:2207`），测试账号发放时充一笔，不加新的提额规则。测试身份自带的免费额度是一次性的终身赠额（iOS 1,000,000 tokens），自动化很快用完，之后 402；充入的余额长期有效，扣减顺序是先免费额度、后余额。管理员令牌不出 pod，接入脚本不能直接调——**发放测试账号时把 tenant、client id、该测试身份的 sub 三样发给 burrow**，由它在 pod 内充，幂等键 `sim-test:<app>:<sub>`。金额待主人定成固定规则（burrow 建议每个测试身份 50,000,000 tokens，用完再申请、不自动续；主人批了就记进文档，之后同规则的不必逐个请示）。测试流量花的是真实上游费用，也会混进用量报表——测试身份的 sub 清单要发给 burrow 登记为「测试身份」，报表剔除，清单变了要更新。
  2. **内购**：选「测试身份不走内购」，用充额度/一次性授予；**生产不加「信任 StoreKit 测试证书」的开关**（模拟器 StoreKit Testing 的交易由本机测试环境签名，没有可以钉死的稳定根；一旦放行，等于任何人用 Xcode 都能伪造购买）。只按余额判断的应用（Modelora、Doodra 都是这样），充了余额就等于 Plus；**要读订阅字段（plan / period）的应用充余额不够**——这类应用要报给 burrow，它评估加一个「管理员授予订阅」的操作，要主人批。要在模拟器里测购买界面：App 看到 `Transaction.environment == .xcode` 就本地放行、不调网关（仅调试构建）；网关对这类交易会按验签失败拒绝。真要走通服务端验签只能真机沙盒。
- 设备数上限：默认 3 台（买了终身版才是 8；`MaxDevicesPerUser`，按应用可覆盖，Debug Agent 是 5；`backend/db.go:828–835`）。burrow 不放宽，要求模拟器用**稳定的 deviceId**（否则撞 403）。VirtualCourt 要的是「放宽到 ≥20 或按名解绑」，因为它用一次性模拟器，UDID 每次都变，而且 12-09 审核员的设备被挤成第四台出过事。两边能合上的做法是 SkillsGen 现在的做法：**测试构建里写死 deviceId**（SkillsGen 用 `skillsgen-ui-testing` / `skillsgen-live-test` 两个固定值，从没撞过上限），不随 UDID 变。待 VirtualCourt 确认它的客户端能否在测试构建里固定 deviceId；不能的话仍需要 burrow 给按名解绑的接口。
- burrow 自家 App 不接 ggid（iOS/macOS=SIWA、Android=Google、HarmonyOS=华为账号），本方案不覆盖它；它在测试环境用邮箱验证码开发登录（`ALLOW_DEV_EMAIL_CODE=1`，验证码直接在响应里），内购和推送仍只能真机。

## 4. "所有需要物理认证的点"的绕过矩阵

两路独立的只读清点（SDK 一路，服务端一路）对着代码逐项核对的结果。判定含义：

- **密码登录即绕过**：密码登录路径根本不会遇到这个点；
- **测试准备后绕过**：不改服务端，但测试环境要准备一样东西；
- **只能真机**：输入本身只能由真实设备或苹果/谷歌产生，无法诚实地模拟。

**没有任何一项需要改服务端代码。**

| 点 | 侧 | 它需要什么 | 判定 | 准备 / 说明 |
|---|---|---|---|---|
| Sign in with Apple（原生面板） | ggid | 设备上的 Apple 授权码 | 密码登录即绕过 | — |
| Sign in with Apple / Google（网页连接器） | ggid | 浏览器里的交互式第三方登录 | 密码登录即绕过 | — |
| Google 原生登录 | ggid | 设备上的 Google 账号授权码 | 密码登录即绕过 | — |
| 登录票据 → authorize（JSON） | ggid | 一次性 60 秒票据 | 密码登录即绕过 | 这条路径本身 |
| 密码授权（grant_type=password） | ggid | 用户名密码 | 密码登录即绕过 | 各应用客户端未开启，也不需要开 |
| 登录节流与账号锁定 | ggid | 连续失败才触发 | 密码登录即绕过 | 测试要用对密码；错 5 次同样会锁 |
| 验证码 / 人机校验 | ggid | — | 密码登录即绕过 | 代码里没有接入任何人机校验 |
| 网关限流 | ggid | `/oauth/token` 30 次/分，其余默认桶 | 密码登录即绕过 | 正常测试节奏远低于限流 |
| 授权同意（首次登录） | ggid | 用户同意 | 基础范围（openid/profile/email）不需要同意；扩展范围需同意 | SDK 的自动同意，或 `POST /oauth/consent decision=approve` |
| 原生客户端校验 | ggid | PKCE S256 | 密码登录即绕过 | authorize 不检查 bundle/scheme |
| 退出登录 / 吊销令牌 / 全部会话 | ggid | 令牌本身 | 密码登录即绕过 | — |
| 改密码 | ggid | 旧密码 | 密码登录即绕过 | — |
| 删除账号 | ggid | 密码持有证明 | 密码登录即绕过 | — |
| 绑定/解绑 Apple、Google 身份 | ggid | 重新认证 | 密码登录即绕过 | — |
| 会话/设备管理、恢复码、升级认证 | ggid | 令牌 / 测试保存的恢复码 | 密码登录即绕过 | — |
| 设备授权（RFC 8628）的批准 | ggid | 带令牌调用批准接口 | 测试准备后绕过 | 用密码登录拿到的访问令牌批准 |
| MFA：TOTP | ggid | 6 位验证码；登记接口会返回密钥 | 测试准备后绕过 | 测试账号不登记 MFA；需要测 MFA 时由测试按密钥算码 |
| MFA：短信验证码 | ggid | 短信 | 测试准备后绕过 | 开发模式下验证码写日志；测试账号不登记短信 |
| MFA：邮箱验证码 / 魔法链接 | ggid | 邮件 | 测试准备后绕过 | 开发模式下令牌写日志，或带 API 的测试邮箱 |
| MFA：WebAuthn 作为第二因素 | ggid | 真实 WebAuthn 证明 | 测试准备后绕过 | 虚拟认证器；没有开发开关 |
| Passkey 登记与登录 | ggid | 平台认证器（Face ID / 安全隔区） | 测试准备后绕过 | 虚拟认证器 + `webauthn_config.rp_origins`；测试账号不用 passkey |
| 生物特征登记/校验、设备证明 | ggid | 合成载荷 / 信任级别声明 | 测试准备后绕过 | 测试可以提交合成值 |
| 注册时的邮箱验证 | ggid | 邮件里的 24 小时令牌 | 测试准备后绕过 | 带 API 的测试邮箱，或租户关闭"注册必须验证邮箱" |
| 改邮箱 / 设邮箱 | ggid | 两个地址的邮件令牌 | 测试准备后绕过 | 开发模式下两个令牌都写日志 |
| burrow `/auth/token`（Apple、Google、GGID、邮箱码四个分支） | burrow | GGID 分支：GGID 的 ID 令牌 + 认识的 bundle | 密码登录即绕过 | 走 GGID 分支；其余分支用不到 |
| burrow 的一应用一客户端绑定、应用白名单 | burrow | 配置 | 密码登录即绕过 | 沿用应用现有客户端与 bundle，不改 |
| burrow 的设备绑定、会话令牌 | burrow | 客户端自选的 deviceId 字符串 | 密码登录即绕过 | 任意稳定字符串 |
| burrow 的每账号设备数上限（默认 3 台，终身版 8，按应用可覆盖） | burrow | 不超过上限的设备行 | 测试准备后绕过 | 稳定 deviceId：测试构建里写死（SkillsGen 做法）；burrow 不放宽上限（见 3.4） |
| burrow 的每日免费额度 | burrow | 按（身份，平台）记账 | 密码登录即绕过 | 模拟器更换设备不影响额度；大流量见 3.4 |
| burrow 的账号删除 | burrow | 会话令牌 | 密码登录即绕过 | — |
| burrow 的推送令牌登记 | burrow | 真实 APNs/FCM 令牌才会真的推送 | 测试准备后绕过 | 登记接口接受任意字符串；收不到真实推送 |
| burrow 的邮箱验证码登录 | burrow | 邮件验证码 | 测试准备后绕过 | `ALLOW_DEV_EMAIL_CODE=1` 时响应直接带码；本方案不需要它 |
| **苹果内购验证、交易查询、服务器通知** | burrow | 苹果签名的交易（根证书钉死）；沙盒需开关 | **只能真机** | 模拟器的 StoreKit Testing 证书验不过；替代：`POST /admin/credit` 给测试身份充额度，或一次性授予 Plus |
| **真实推送投递** | burrow | 真实 APNs 令牌 | **只能真机** | 模拟器做不到 |
| Google Play 内购验证 | burrow | Play Developer API 验证 | 测试准备后绕过 / 只能真机 | 配好许可测试账号 + 服务账号可在模拟器测；否则真机 |

**清单之外的、本质上的边界**（第 7 节）：Sign in with Apple 自身的行为、App Attest 一类的设备证明、真实沙盒内购、真机推送。

**两条要一起处理的附带事项**：

1. "注册必须验证邮箱"对测试账号的影响：测试账号由接入脚本创建时直接把邮箱标记为已验证，不走邮件。
2. 带扩展权限（需同意）的应用：测试首次登录要么用 SDK 的自动同意，要么由接入脚本预先为测试账号记录同意。

## 5. 平台路线

| 平台 | 今天 | 改造后 | 仍需真机 |
|---|---|---|---|
| iOS / macOS（Swift） | 密码登录已可用；Apple 面板在模拟器不可用 | 测试账号 + 文档 | SIWA 自身、App Attest、真实沙盒内购、真机推送 |
| iOS / Android（React Native） | Apple 面板在模拟器不可用；Google 需要交互账号；托管登录需人工输入 | `signInWithPassword` + 测试账号 | 同上；Android 的 Google 登录交互 |
| Android 原生（将来的终端用户 SDK） | 无终端用户 SDK | 实现规范 §1.3，密码登录为第一路径 | Play 内购的沙盒 |
| Windows（将来的终端用户 SDK） | 无 | 同上 | Windows Hello / Web 账户管理器相关的流程 |

## 6. 安全边界

- 这不是后门：密码登录今天就能用 curl 完成；SDK 只是让它可编程。保护仍全在服务端。
- 不新增客户端、不新增授权类型、不放宽任何校验。
- 唯一要守住的一条：**测试账号的凭据不能进生产包**。配套：账号不带支付手段、额度可控、密码可随时轮换、锁定策略照常生效（测试用错密码 5 次同样会锁）。

## 7. 做不到的（诚实的边界）

- **Sign in with Apple 自身的行为**：首次登录取姓名、Apple 侧撤销与账号删除的联动——模拟器里没有 Apple 身份，这些只能真机验证。
- **App Attest / DeviceCheck 一类的设备证明**：模拟器不提供，若以后接入方用到，只能真机。
- **真实内购**：沙盒购买需要真机与沙盒账号；模拟器只有 StoreKit Testing。
- **真机推送**：模拟器收不到真实的 APNs 推送。

## 8. 工作量与分工

| 事项 | 谁 | 估算 |
|---|---|---|
| React Native SDK：`signInWithPassword` + MFA + 测试 + README | ggid（我） | 约 1 天 |
| 规范与文档：§1.3 错误码、测试模式一节、Swift README 补段 | ggid | 约 2 小时 |
| 测试账号并入接入脚本 | ggid | 约 2 小时 |
| 测试身份登记为「测试身份」（报表剔除）、pod 内充额度；若有读订阅字段的应用，评估「管理员授予订阅」 | burrow | 已同意方案；金额等主人定 |
| **拍板**：每个测试身份的固定赠额（burrow 建议 50,000,000 tokens）；是否批准「管理员授予订阅」；批准为 SkillsGen、VirtualCourt、周易·命理各建一个测试账号 | 主人 | — |
| 各应用：开发构建里调用密码登录、凭据放本地配置 | 各接入团队 | 各自约半天 |
| Android / Windows 终端用户 SDK | 以后立项 | 另估 |

## 9. 待确认（发给每个接入方的问题）

1. 你用哪个 SDK、哪些平台、哪些登录方式（SIWA、Google、托管登录、passkey）？
2. 在模拟器或自动化（截图、UI 测试）里，你的流程被哪些"需要真机或人工"的步骤卡住？请列全，包括 ggid 之外的（内购、推送、Face ID 等）。
3. 按本方案改造后，这些卡点是否都能绕过？哪些不能？
4. 你需要的形态：只在测试代码里可编程登录，还是界面上也要一个开发用的登录入口？是否需要我提供测试账号？

追问（来自 burrow 2026-12-21 的答复，已发给相关接入方）：

5. （VirtualCourt、周易·命理）你的应用是只看余额，还是要读订阅字段（plan / period）？后者充余额不够，要 burrow 评估「管理员授予订阅」，需主人批。——周易·命理已回：只看余额，不需要；VirtualCourt 待回。
6. （VirtualCourt）你的测试构建能不能把 deviceId 写死（SkillsGen 的做法），不随模拟器 UDID 变？能的话设备上限那一条就闭合了，burrow 不必放宽。

已登记的生产应用：GGID Console、VirtualCourt iOS、周易·命理 iOS、Debug Agent、MacSight（iPhone 与 Mac）、点播站、LanFriends（Mac App Store）、SkillsGen（App Store）、GGAiChat、GGAiDoodle。burrow 的应用白名单还包含 Burrow、PocketGopher 与 ggai 团队的其余应用。

## 10. 确认记录（进行中：7 家已问，已回 5 家）

| 接入方 | SDK / 平台 | 卡点 | 改造后都能绕过？ | 缺口 / 诉求 | 回复时间 |
|---|---|---|---|---|---|
| VirtualCourt iOS / macOS | Swift `GGIDClient`（经 PlusKit 封装），一个客户端两个平台；用户名密码（含 mfaCode）、注册、SIWA；passkey 与邮箱验证码没在 app 里实现 | SIWA；沙盒内购（StoreKit Testing 验不过，现在要主人手工登录沙盒 Apple ID，模拟器一删就丢）；设备行数（每台新模拟器占一行，跑完必须解绑，12-09 挤过审核员）；沙盒购买表单上的一次点击 | **是**，前提：(i) 测试账号有密码、邮箱预验证、不登记 passkey/2FA；(ii) 内购那步用 `/admin/credit` 或一次性授予 Plus 替代，staging 和生产都要能做；(iii) 测试账号的设备上限放宽（≥20）或有按名字解绑的接口——burrow 答复不放宽、要求稳定 deviceId；候选解法是测试构建里写死 deviceId（见 3.4），待其确认。仍只真机：SIWA 自身、真实沙盒内购、真机推送——接受 | 要一个 VirtualCourt 测试账号（iOS/macOS 共用，不用审核员的 demo 账号）；只要可编程登录；Swift README 写清 MFA 分支与错误码 | 2026-12-21 |
| SkillsGen（App Store） | Swift `GGIDClient`（vendored），iOS 17+/macOS 14+；SIWA + 用户名密码 + Apple 令牌兜底 | 无：自动化（UI 测试、审核截图三套）今天已全走密码表单 `client.signIn(username:password:)`；SIWA 从不自动化 | **是**，已是现状；Swift 侧零改动。仍只真机：SIWA 自身、真实沙盒内购（购买→加额度的闭环没在模拟器测过）、推送（不用） | 要一个独立的 `skillsgen.simulator` 账号——现在 `skillsgen.test` 同时是商店审核演示账号和自动化账号，额度、状态、锁定互相污染。界面不要开发用登录入口（商店对隐藏/演示功能敏感）；只要可编程登录 | 2026-12-21 |
| ggai | 待回复 | | | | 待回复 |
| burrow 自家 App（iOS / macOS / Android / HarmonyOS） | **无 ggid SDK**；iOS/macOS=SIWA、Android=Google、HarmonyOS=华为账号 | SIWA、苹果内购、真机推送、Siri Intents | 不适用（未接 ggid；测试环境有邮箱验证码开发登录 `ALLOW_DEV_EMAIL_CODE=1`，内购和推送仍只能真机）。作为服务方：同意方案，登录链路零改动，额度与内购两条已定（见 3.4） | 无；自家 App 以后若接 ggid 再按本方案申请，只要测试代码里可编程登录 | 2026-12-21 |
| 周易·命理 iOS | Swift `GGIDClient`（vendored，基线 ggid 8d66c460），`signInMethods: [.apple]`；SIWA（SDK 原生面板）+ 用户名密码（自己的面板，consent 由 `approveConsent` 自动过）；不用 passkey/生物特征/社交连接器 | ① Apple 面板模拟器不可用——UI 测试现在用 `GG_GGID_APPLE_STEP=signedIn` 的应用内替身（内存会话，不走 ggid）；唯一走真路径的是可选测试 `testReviewAccountSignIn`（密码），但用的是 App Store 审核账号 `mingli-review`，不敢拿它跑自动化；② 内购入账（StoreKit Testing 交易本地成立，但 JWS 提交网关由 burrow 验签，测试证书验不过）；③ 自动化消耗每日免费额度；④ 非认证但模拟器没有：摇一摇、罗盘朝向、相机；无推送 | **登录能绕过**（Swift SDK 已有 `signIn`，面板在用；拿到独立测试账号后所有流程都能用真会话，替身只留给 Apple 面板的界面检查）。内购入账不能靠登录绕过——burrow 已选充额度。**追问已回**：付费阅读只看 available = 免费余量 + balance + 阅期余量，plan / period 只用来显示「当前阅期」一行，没有也不影响功能，所以**不需要「管理员授予订阅」**；接受每个测试身份 50,000,000 tokens、幂等键 `sim-test:mingli:<sub>`、用完再申请不自动续 | 要 MingLi 专用测试账号（`mingli.simulator`，有密码、不登记 MFA/passkey，凭据走 `~/.secrets/ggid/`）；要 burrow 给这个身份充额度（burrow 已答复：账号发放时用 `/admin/credit` 充，金额等主人定）；可编程登录就够，不要开发用登录入口；摇一摇/罗盘/相机仍只能真机 | 2026-12-21 |
| Debug Agent | 待回复 | | | | 待回复 |
| PocketGopher iOS / Mac / Android | **不接 ggid**：iOS/Mac 走 SIWA → burrow `/auth/token` 的 Apple 分支，Android 走 Google 分支；仓里没有 ggid SDK/调用，也没有接入计划 | 只有 SIWA 自身（模拟器弹不出 Apple 面板）；推送不涉及 | **是**（与本方案无关）：Debug 构建用 `-fakeSignedIn 1` + `-authBaseURL` 绕过（mock 网关，或 burrow 给模拟器 deviceId 签的一次性会话）；真机链路（SIWA → 设备绑定 3 台 → 401 解绑）只在真机验 | 无。若以后主人决定让 PocketGopher 改走 ggid 密码登录，再按规范 §1.3 登记 | 2026-12-21 |
| MacSight/Deskora、LanFriends、点播站 | LAN 上没有在线的代理，方案还没送到 | | | | 未联系上 |

"都能绕过？"一栏的判定标准：接入方自己说"是"，并且列出的剩余卡点都属于第 7 节里承认做不到的那几类。有前提的"是"（如 VirtualCourt 的三条）算已确认，前提进第 8 节的待办，由对应的人落实；落实前这条仍是开口项。
