# 模拟器测试模式：接入应用在不依赖设备物理认证的情况下使用 ggid 与 burrow 的全部能力

状态：**方案 v1.3——10 个接入应用全部确认，主人 2026-12-21 拍板：测试身份无限量额度（条件：不可被正常路径发现和使用）、「管理员授予订阅」批准、测试账号批准。进入执行准备。**未改动任何服务端或 SDK。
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
5. burrow 侧的"额度"与"内购验证"**已定**（2026-12-21）：测试账号发放时用 `POST /admin/credit` 充一笔（金额等主人定成固定规则，burrow 建议每个测试身份 50,000,000 tokens），测试身份不走内购、生产不加信任 StoreKit 测试证书的开关；设备上限不放宽，测试构建里写死 deviceId。真正还开放的只剩：执行（第 8 节；三项拍板已于 2026-12-21 完成）、少数**本质上只能真机**的行为（第 7 节）。登录限流已核实并写进第 4 节（按账号每小时 10 次、成功失败都计次；测试纪律：每轮一次登录、复用会话）。
6. **接入方确认结果**（第 10 节）：登记的 10 个应用**全部回复**。接 ggid 的 6 家（SkillsGen、VirtualCourt、周易·命理、Debug Agent、LanFriends、MacSight，全是 Swift SDK）与 ggai 的两个 React Native 应用（Modelora、Doodra）都确认：**密码登录能绕过全部登录类卡点**；点播站是网页应用，托管页密码登录本就能无头跑，没有只能真机的点。剩余卡点只有 SIWA 自身、真实沙盒内购、真机推送、摇一摇/罗盘/相机/扫码这类本来就只能真机的。不接 ggid 的 3 个应用（PocketGopher、Burrow 自家、GGAiAce）不在覆盖范围内，已如实记录。接入方提出并已写进方案的诉求：测试账号必须与商店审核账号分开（3 家都踩过）；ggai 例外地需要一个构建期开关的界面入口；Swift README 补 MFA 分支与错误码（VirtualCourt、MacSight）。

## 2. 查实的事实

### 2.1 SDK（`sdk/` 下共 14 个目录）

| SDK | 形态 | 终端用户登录（规范 §1.3） | 设备相关步骤 | 结论 |
|---|---|---|---|---|
| `swift`（GGIDClient，iOS 15+/macOS 13+） | 原生终端用户 SDK | **已实现**：`signIn(username:password:)` `GGIDClient.swift:120`；`verifyMFA` `:146`；`approveConsent` `AuthorizationCodeFlow.swift:199` | Apple 原生面板 `AppleNativeSignIn.swift:86`（有 Web 回退）；连接器登录走 `ASWebAuthenticationSession` `SocialSignIn.swift:162`（人工） | 模拟器里今天就能用密码登录 |
| `swift-ui`（GGIDClientUI） | SwiftUI 薄层 | 经 `GGIDAuthFlow.swift:112` 调 `client.signIn` | 同上 | 同上 |
| `react-native`（@ggid/react-native 0.1.0） | 终端用户 SDK | **已补上（2026-12-21，PR #1061 → `prod-source-baseline` d0604998b）**：`signInWithPassword({username,password}, mfaCode?)` + `verifyMFA(challenge, code)`，verify → 票据 → authorize（遵守 `authorizeRedirect`）→ token，类型化错误码；此前密码只用于删除账号的持有证明 | Apple 原生 `appleAuthSession.ts:84`（模拟器不可用，`signInWithApple` 会回退到浏览器流程 `client.ts:558`）；托管登录走应用内浏览器 `webAuthSession.ts:121`（人工） | **缺口**：需加 `signInWithPassword` |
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
| React Native | **加 `signInWithPassword({username, password}, mfaCode?)`**：verify → `followAuthorizeAsApi(url + auth_ticket)` → `exchangeCode`；MFA 时抛 `mfa_required` 并提供 `verifyMFA(challenge, code)`；授权决定沿用 `automaticallyApproveConsent` / `approveConsent`；`signInWithPassword` 同时挂在 `GGIDClient` 和 `useGGIDAuth` 上，遵守 `authorizeRedirect:'api'`（iOS 不开浏览器），`mfa_required` / `consent_required` 为类型化错误码（ggai 的要求） | `client.ts:1042 followAuthorizeAsApi`、`:1061 exchangeCode`、`:213 parseAuthorizeResponse`、`pkce.ts`、钥匙串存储、刷新 |
| 服务端型 SDK（go/node/java/csharp/…） | 不改（它们不是终端用户登录） | — |
| 以后的 Android（Java/Kotlin）、Windows（C#）终端用户 SDK | 实现规范 §1.3 时**必须把密码登录作为第一条路径**（Android 上本来就没有 SIWA；Windows 没有"系统级 Apple 登录"） | 规范 §1.3 |

规范文档要补三处：`auth_ticket` 有效期以代码为准（60 s）；`signIn` 的错误码清单里写明 `mfa_required` / `consent_required` / `password_change_required` 的自动化处理方式；加一节"测试模式"。

### 3.3 测试账号

- 每个接入应用一个**模拟器测试账号**：用户名形如 `<app>.simulator`，有密码、邮箱已验证、**不登记任何 passkey、短信或邮箱二次验证**（需要 MFA 的测试用 TOTP，密钥由测试持有），首次登录的授权决定：服务端只在请求含**非基础 scope** 时才要同意页，`openid profile email` 是写死的基础 scope，但 **`offline_access` 不算基础**（`services/oauth/internal/server/server.go:802–831`），所以测试账号首次登录会得到一次 `consent_required`，由 SDK 自动批准（`automaticallyApproveConsent` / `approveConsent`）一次，服务端记住（`rememberConsentGrant`），之后同一账号同一客户端不再问（ggai 问的，已从代码查实）。
- **必须与商店审核用的演示账号分开**（SkillsGen、VirtualCourt、周易·命理 三家都提出）：同一个账号既给审核员看又给自动化跑，会互相污染——自动化消耗它的额度、占它的设备名额、改它的状态（审核员看得到），密码连续错 5 次的锁定会同时打断审核演示和自动化。三家今天的自动化要么就跑在商店审核账号上（`skillsgen.test`、`mingli-review`），要么用应用内替身绕开 SDK（`GG_GGID_APPLE_STEP=signedIn`）——所以**独立测试账号是整份方案里最直接见效的一项**。
- 界面上**默认不加**开发用的登录入口（SkillsGen、VirtualCourt、周易·命理、Debug Agent 四家明确不要：商店对隐藏/演示功能敏感，Debug Agent 更是产品只显示 Apple 登录；周易·命理会自己加一个启动参数用 `signIn` 预置会话给截图流程用，不涉及界面）。**ggai 是例外**：Modelora / Doodra 的商店截图用 Release 模拟器包（没有 Metro 和开发菜单，`__DEV__` 为 false），"只在测试代码里可编程"覆盖不到，所以要一个界面入口。约束：构建期开关（模拟器测试专用 configuration 的 xcconfig 项，如 `GGID_SIM_LOGIN=1`），App Store 归档配置里整段编译掉——两个 App 的审核备注写了"iOS 唯一登录方式是 Sign in with Apple"（4.8），密码入口不能进商店包。这是 ggai 自己的应用侧决定；SDK 不提供任何"开发登录界面"。
- 账号创建并入应用接入脚本（`nativeapp-register.py` 旁边加一步），凭据交给接入团队；生产租户里它就是一个普通用户。
- 凭据只能放在本地未提交的配置或 CI secret 里（例如经环境变量传给测试运行器），不能进仓库、不能进生产包。ggai 要求凭据**不走 LAN 明文**：写到本机 `~/.secrets/ggid/<app>.simulator.json`（权限 600）或 1Password，只告诉路径；SkillsGen、周易·命理、Debug Agent 也都是本地文件方式。
- **macOS 沙盒应用的钥匙串**（MacSight 提出）：没有 application identifier 的开发 / ad-hoc 构建写钥匙串报 -34018，ggid 会话和账号会话都存不下，登录完不成；TestFlight / 商店构建带 identifier 没问题。测试要么用带 identifier 的签名构建，要么经 SDK 的注入口（`GGIDClientSignIn(sessionStore:)`）用内存存储——MacSight 的 AppModel 还没露这个口（它自己的 7.4 欠账）。普通 Mac 上 TCC（屏幕录制 / 辅助功能）要人工给一次，测试机已用脚本自动给。
- **主人 2026-12-21 的条件：测试身份无限量，但没有人可以通过正常路径发现和使用这些账号。** ggid 侧没有现成机制（`users` 表只有 status / email_verified 等列，代码里没有测试账号、限定客户端、限定登录方式的概念），所以保护分三层：
  1. **凭证**：密码 32 位随机，只存在测试机本机 `~/.secrets/ggid/<name>.json`（权限 600）或 CI secret，不走 LAN、不进仓库；用户名虽能被注册接口枚举到（"用户名已存在"），没有密码就无害；暴力破解被 5 次失败锁 30 分钟 + 每小时 10 次登录节流挡住；泄露即换密码。
  2. **burrow 侧绑定（关键）**：无限量额度在 burrow，由 burrow 把每个测试身份的 sub 登记为「测试身份」并**绑定到唯一一个 bundle**——别的应用拿这个身份的 ID 令牌来换网关 key 一律拒绝。即使凭证泄露，能用的也只有那一个应用的额度，而且在 burrow 的报表里是可剔除、可告警的一行（异常来源、异常用量）。
  3. **创建路径（已执行，2026-12-21）**：脚本 `.ggcode/scratch/ggid-live-check/make-simulator-account.py`（check / create <app> / create-all / list）——凭据先写本机 `~/.secrets/ggid/<username>.json`（0600）再发请求；经公开注册接口建号（邮箱 `<username>@ggcode.dev`，主人说任意 ggcode.dev 地址都能收信；避开 noreply / postmaster 等角色地址）；随即像 App 一样登录一次（verify → 票据 → authorize → token），既证明账号对这个客户端可用，也把该客户端的同意预先记下，接入方首次登录不会再碰到同意页；再以运维管理员身份把邮箱标记为已验证（`POST /api/v1/users/{id}/verify-email`，用的就是接入脚本一直在用的运维管理员）；最后登出所有会话、吊销令牌、只读回读 0 会话 0 设备行。生产链路约每 10 次有 1 次空回：注册不被重试，凭据文件留在 pending，下次运行先查用户名再续跑。账号表见第 11 节。
  不做：ggid 服务端改动（限定客户端的账号标志等）——现有机制下 burrow 侧绑定已覆盖资金风险；若以后要把"测试身份"做成 ggid 的一等概念再立项。

### 3.4 burrow

- 登录链路零改动（burrow 已确认）：`/auth/token` 的 GGID 分支只认「ID 令牌有效 + aud 是该应用绑定的那个客户端 + 应用在白名单」，与用什么凭证登录无关；一应用一客户端绑定不动；测试账号凭据不进生产包，burrow 同意。
- burrow 已定的两件事（2026-12-21 回复）：
  1. **额度**：用现有的 `POST /admin/credit`（`backend/server.go:2207`），测试账号发放时充一笔，不加新的提额规则。测试身份自带的免费额度是一次性的终身赠额（iOS 1,000,000 tokens），自动化很快用完，之后 402；充入的余额长期有效，扣减顺序是先免费额度、后余额。管理员令牌不出 pod，接入脚本不能直接调——**发放测试账号时把 tenant、client id、该测试身份的 sub 三样发给 burrow**，由它在 pod 内充，幂等键 `sim-test:<app>:<sub>`。金额：**主人 2026-12-21 已定——测试身份无限量**，条件是没有人可以通过正常路径发现和使用这些账号（设计见 3.3）；如何表达"无限量"（超大余额还是标志位）由 burrow 定——**burrow 已定做法（2026-12-21）**：新表 `test_identities`（sub 主键、bundle、tenant、client、备注），管理员接口登记 / 注销（注销即时生效，出事一秒停掉）；`/auth/token` 的 GGID 分支查这张表，是测试身份而请求的 bundle ≠ 登记的 bundle → 403 `TEST_IDENTITY_APP_MISMATCH`；无限量用**标志位**（跳过额度判断，用量照常入账并打「测试」标记），不做超大余额；安全网：每个测试身份一个**日上限**（burrow 建议 2 亿 tokens / 天，超过即 402 并告警）；用量行带 `is_test`，日报与 `/admin/usage` 汇总排除、测试用量单独列一行；三类告警（bundle 不匹配被拒、超日上限、单日用量超前 7 天均值 10 倍）。登记格式一行一个 JSON：`{"app":"<bundle id>","tenant":"default","client":"gcid_…","sub":"<ggid sub>","note":"<app> 模拟器测试账号"}`；MacSight 不用登记。排期：burrow 手上的审核规则项目之后，一个 PR 上 burrow-test，prod 由主人定——**已上线（2026-12-21 20:52，burrow prod r5386c6a）**：#378（登记表 + 绑定 + 标志）+ #380；六个身份已登记（skillsgen、VirtualCourt、Mingli、ggaichat、Doodra、LanFriends），各绑各的 App；burrow 用 10 分钟探测 key 验过：错误 App → 403，自己的 App → 200。登记表的增删改走 `PUT /admin/test-identities`（整体替换，文档 docs/simulator-test-identities.md）；要停掉某个账号就把它那行 `disabled=true`（立刻变回普通用户），**不要删行**——删掉的会在下次迁移时重新种回。标志覆盖网关**所有**闸门：余额 / 周期额度 / 免费档日计数，以及图片 / 视频的每日免费次数（原来漏了，#380 补上：登记身份在它自己的 App 上不占免费次数、不会被这个上限拒），只剩每日 2 亿 tokens 兜底；`/v1/quota` 对登记身份显示 `testIdentity: true`、不显示 freeModelDaily。网关只有「身份额度」一套口径，没有「按模型的配额」——对话模型不受按天计数影响，按天计数的只有图片 / 视频的免费次数。测试流量花的是真实上游费用，也会混进用量报表——测试身份的 sub 清单要发给 burrow 登记为「测试身份」，报表剔除，清单变了要更新。
  2. **内购**：选「测试身份不走内购」，用充额度/一次性授予；**生产不加「信任 StoreKit 测试证书」的开关**（模拟器 StoreKit Testing 的交易由本机测试环境签名，没有可以钉死的稳定根；一旦放行，等于任何人用 Xcode 都能伪造购买）。只按余额判断的应用（Modelora、Doodra 都是这样），充了余额就等于 Plus；**要读订阅字段（plan / period）的应用充余额不够**——这类应用要报给 burrow，它评估加一个「管理员授予订阅」的操作，要主人批——**主人已批，burrow 做法**：新接口 `POST /admin/entitlement`（给身份 + 应用写一条权益：产品、计划、起止时间、来源 admin、不自动续订，幂等，复用 `/iap/verify` 入账的那段写入），管理员令牌不出 pod、每次记一行发布记录；VirtualCourt 授 lifetime，LanFriends 两个订阅商品各授一条（期限建议 10 年）——**已执行（2026-12-21 20:52）**：VirtualCourt 终身（8 设备、每日 30 万），LanFriends 月 + 年（年付生效，6000 万 / 期，到 2036-12）。要在模拟器里测购买界面：App 看到 `Transaction.environment == .xcode` 就本地放行、不调网关（仅调试构建）；网关对这类交易会按验签失败拒绝。真要走通服务端验签只能真机沙盒。
- 设备数上限：默认 3 台（买了终身版才是 8；`MaxDevicesPerUser`，按应用可覆盖，Debug Agent 是 5；`backend/db.go:828–835`）。burrow 不放宽，要求模拟器用**稳定的 deviceId**（否则撞 403）。VirtualCourt 要的是「放宽到 ≥20 或按名解绑」，因为它用一次性模拟器，UDID 每次都变，而且 12-09 审核员的设备被挤成第四台出过事。两边能合上的做法是 SkillsGen 现在的做法：**测试构建里写死 deviceId**（SkillsGen 用 `skillsgen-ui-testing` / `skillsgen-live-test` 两个固定值，从没撞过上限），不随 UDID 变。VirtualCourt 已落地（`VC_PLUS_DEVICE_ID`，本地提交 12a3e79）；LanFriends 的 deviceId 是装后随机 UUID 存 UserDefaults `gateway.device.id`，不绑硬件，stay 启动前写死即可。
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
| 账号锁定 | ggid | 连续失败 `MaxAttempts` 次、锁 30 分钟（`lockout_policy_config_handler.go:27`） | 密码登录即绕过 | 测试要用对密码；错 5 次同样会锁 |
| 登录节流（暴力破解保护，和锁定是两套） | ggid | 按（租户 + 用户名）**每小时 10 次登录，成功、失败都计次**，每次 `/api/v1/auth/verify` 各算一次（`services/auth/internal/service/auth_service.go:1075–1089` `CheckBruteForce`，键 `ggid:bf:user:<tenant>:<username>`，超限 429）；按来源地址每分钟 20 次 | 测试准备后绕过 | 一轮自动化只登录 1 次、复用会话（网关会话 30 天）；要在 ggid 层静默续期，授权请求的 scope 须带 `offline_access`（服务端在换码时据此发刷新令牌，`grant_authorization_code.go:276–280`；它不在基础 scope 里，所以首次登录多一张同意页，之后记住）。9 个接入方客户端在生产登记表里**都已登记** `offline_access`（2026-12-21 核实）。`/oauth/token` 每来源地址每分钟 30 次在网关令牌桶（`services/gateway/internal/middleware/token_bucket.go:184`，`GATEWAY_OAUTH_TOKEN_RATE_PER_MINUTE` 可调、设 0 关闭），按地址计，自动化不容易碰到 |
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
| macOS 钥匙串（沙盒应用无 application identifier 时写入 -34018） | macOS | 存不下的 ggid / 账号会话 | 测试准备后绕过 | 带 identifier 的签名构建，或经 SDK 注入口用内存 sessionStore（见 3.3） |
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
| React Native SDK：`signInWithPassword` + MFA + 测试 + README | ggid（我） | **已完成**：PR #1061 合入 `prod-source-baseline`（d0604998b），15 套件 / 197 测试，两个 ggai 测试账号用它对生产实登过；npm 发版由主人定 |
| 规范与文档：§1.3 错误码、测试模式一节、Swift README 补段 | ggid | 约 2 小时 |
| 测试账号并入接入脚本 | ggid | 约 2 小时 |
| 测试身份登记为「测试身份」（报表剔除）、pod 内充额度；若有读订阅字段的应用，评估「管理员授予订阅」 | burrow | 已同意方案；金额等主人定 |
| **已拍板（2026-12-21）**：测试身份无限量额度（条件：不可被正常路径发现和使用，见 3.3）；「管理员授予订阅」批准（VirtualCourt lifetime、LanFriends 订阅截图）；测试账号批准（skillsgen、VirtualCourt、mingli、ggaichat、ggaidoodle、macsight 各一个，LanFriends 1–2 个，点播站一个） | 主人 | 已完成 |
| **已拍板（2026-12-22，主人直接对 ggai）**：Modelora 的免费模型换成 **GLM 5.3 Flash**（唯一不计额度的模型），GLM 4.7 Flash 恢复计价、仍可选；新用户默认工作台 = DeepSeek V4.1 Flash + GLM 5.3 Flash。App 侧已改未发（modelora-ggid 29ebfcc：免费标注与 Plus 页文案、模型顺序、测试、商店描述同步；2.0.1 截图下次重拍）；网关侧由 ggai 直接请 burrow 改：`glm-5.3-flash` hop 定价 0、`glm-4.7-flash` 恢复计价、/v1/quota 的 freeModel 指向 5.3；**发版顺序：App 必须等网关生效后再发**（否则「App 说免费、网关照扣」），不进审核中的 2.0.1 | burrow（定价）+ ggai（App 发版，生效后在 burrow-test 核对 5.3 不扣、4.7 扣） | 已完成（网关侧；**prod 已验**：ggai 用 ae4bdfc 的 test 模拟器构建对 prod 默认工作台跑一轮——DeepSeek 200（38/13）、5.3 Flash 200（19/34），/quota used 201 → 252，差 51 = DeepSeek 的 38+13，5.3 Flash 一个没记；App 29ebfcc + ae4bdfc 具备发版条件，**发不发待主人一句话**）。**网关已上 burrow-test（rbc78d93，auth 63 / llm 58；PR #388，文档 #389/#390）**：glm-5.3-flash 在对话链、视觉链、高峰起点三处 0 价，用量行保留原始 token 数、sub/paid 记 0，不碰余额也不碰免费额度，每 key 限速仍在。**口径空档（待主人）**：4.7 Flash 在智谱牌价页上输入 / 输出 / 缓存全免费，「恢复计价」没有数可填——burrow 暂保持 0 价；主人若要「劝退价」需给数字；App「4.7 计入额度」的文案按主人决定改。/v1/models、/v1/pricing 都不列对话模型价格，免费标注只能 App 自己写。**ggai 在 burrow-test 跑了一条 5.3 Flash（29ebfcc 的 burrowTest 构建）**：200、首字 7.1 s、usage 19/125；余额不动，但 used 91 → 189、freeRemaining −98——即 5.3 Flash 作为免费模型**在扣每日免费额度**，与 burrow「连免费额度也不扣」的说法不一致；已请 burrow 确认哪个是本意——**查清：是真扣，burrow 的疏漏**：网关的对话链 / 视觉链存在数据库 provider_routes（迁移时按出厂链 ON CONFLICT DO NOTHING 种入，之后以库里的为准），改代码里的出厂价只在全新库生效——burrow-test 上 5.3 Flash 当时仍按 0.8/2.8 计价，15/83 = 98 按旧价折算记进了每日免费额度；本意是「不碰余额也不碰免费额度」，已用 `PUT /admin/routes` 把 burrow-test 库里 chat、vision 两条链的 glm-5.3-flash 改成 0/0（其余 hop、4.7 的 named_only 参数原样），复测一条 5.3 → 用量 0/0/0；已让 ggai 再跑一条对 /quota 的 freeRemaining 应不变——**已对上（ggai，同包 29ebfcc）**：基线 used=189、freeRemaining=199,999,811、balance=0；跑一条 5.3 Flash（200，首字 3.7 s，usage 19/90）后三项完全一致。App 侧无需再改。**教训：改 hop 价格不覆盖已存的链，必须走 /admin/routes**（burrow 补文档）。prod：发 rbc78d93 后同样对 prod 库做这两条 PUT（数据改动），等主人一句话。4.7 的口径主人在 ggai 处选——**主人拍板（2026-12-22）：「prod 切」**（发 rbc78d93 + prod 库两条 PUT；该版叠着 r5e836d2，named-only 502 带内随之一起上，视为已批），并定 **GLM 4.7 Flash 从 App 里拿掉**（ggai ae4bdfc，未发：模型列表只剩 DeepSeek V4.1 Flash + GLM 5.3 Flash，文案 / 商店描述 / 审核备注改为「两个模型」；网关 4.7 保持 0 价、named_only 不动，只是不再有客户端点名它）。主人另问「后端应该还有 ark 的文本和视觉模型可以用」——ggai 读 burrow routes 后的理解待 burrow 确认：Ark 文本 = 对话链 ark 跳 `deepseek-v4-1-flash-261017`（同一 DeepSeek 模型、另一家供应商，现为 fallback，点名看 `ALLOWED_MODELS`）；Ark 视觉 = 网关 vision 链里没有方舟模型（方舟全是生成类：seedream / seedance / seed-audio），若要豆包「看图回答」需加一跳并确认 key 权限。**prod 已切（11:39:58 CST）**：rbc78d93 上 prod（auth 修订 138、llm 140），prod 库 chat / vision 两条链 PUT 完成（5.3 Flash 0/0，其余 hop 与 4.7 的 named_only 原样），burrow 探针 5.3 一条 200、用量 0/0/0、/quota 前后不变；已让 ggai 在 prod 对最后一条，对了即发 App（29ebfcc + ae4bdfc）；回滚点 rd84014f。**方舟两点 burrow 已确认（ggai 理解正确）**：① Ark 文本 = 对话链 ark 跳 `deepseek-v4-1-flash-261017`（¥1/¥4 每 M），同一 DeepSeek 换供应商；prod ALLOWED_MODELS 现为 deepseek-flash / glm-4.7-flash / glm-5.3-flash，该跳点不了名（400 MODEL_NOT_ALLOWED）只做 fallback；要成 lane 需加进 ALLOWED_MODELS（env + 重启，10 分钟，点名后 glm-5.3-flash 兜底）——**待主人点头**；② Ark 视觉 = 需加一跳 vision 链 + 定价 + ALLOWED_MODELS + 实测方舟 key 权限（约 1 小时），需具体模型 id（或先探两个候选 id）——**待主人定**。**主人更正（2026-12-22）**：要的是**方舟自己的**文本和视觉模型，不是换供应商的 DeepSeek——已请 burrow 只探测不改配置：给方舟 key 下的可用模型 + 能力 + 单价清单；文本挑 2–3 个同档候选各实测一条「pong」（首字 / usage / 200）；视觉理解候选实测一条 1x1 红 PNG 带图请求（Modelora 暂不做图片输入，只为摸清家底）。之后主人决定加哪几个（routes 一跳 + 定价 + ALLOWED_MODELS，App 侧加 lane）。**App 发版：主人说「发」，Modelora 29ebfcc + ae4bdfc 走发版流程，网关不用再动**——**已重新提审（21:27 CST，build 2026122201，WAITING_FOR_REVIEW；8 项：版本 + 3 个 token 包 + Plus 订阅组 / 周月年）**：5.3 Flash 免费 + 4.7 移除（工作台 = DeepSeek V4.1 Flash + GLM 5.3 Flash）、心跳保活、401 换 key、带内错误字段、会话持久化；商店 16 个语言文案 / 截图改为两模型版 |
| **方舟自家文本 / 视觉模型上 Modelora 工作台（主人 2026-12-22 提出，待选）**：burrow 只探测未改 routes——方舟 key 下 55 个模型（`GET /api/v3/models`，JSON 在 burrow 仓 .ggcode/scratch/ark_models.jsonl）。文本实测 pong 全 200：Seed 2.0 mini 首字 0.96 s、Seed 2.1 lite 1.27 s、DeepSeek V4.1 Flash 261214 1.24 s、Kimi K3.1 pro 1.61 s、GLM-5.4 1.81 s、Seed 2.2 turbo 1.89 s、Seed 2.1 pro 2.21 s、Seed evolving 0.55 s；burrow 推荐 Seed 2.1 lite / Seed 2.2 turbo / Kimi K3.1 pro（速度选 Seed 2.0 mini），Seed 2.0 pro 已 Retiring。视觉理解（16×16 红 PNG）：Seed 2.x、Coze、Kimi、DeepSeek economy 全答「red」，GLM-5.4 答「Black」不可靠；1×1 图会被部分模型拒（最小 14 px）。价格：清单不带价，仅 DeepSeek 经方舟 ¥1/¥4 与媒体价确定，Seed 2.x / Kimi / GLM 需主人给可读价目表 **主人拍板（2026-12-22）：上 3 个，不要 Kimi（官方价贵、效果不行）——`doubao-seed-2-1-lite-260915`、`doubao-seed-2-2-turbo-261215`、`doubao-seed-2-0-mini-260428`**。官方价目（docs.volcengine.com/docs/ark/model-pricing，在线推理·常规，元/M token 输入 / 输出，缓存命中）：Seed 2.1 lite 0.80 / 2.70（命中 0.16；低延迟 1.60 / 5.40；低优 0.40 / 1.35）；Seed 2.2 turbo 3.00 / 15.00（命中 0.15；低优 1.50 / 7.50）；Seed 2.0 mini ≤32K 0.20 / 2.00，32–128K 0.40 / 4.00，128–256K 0.80 / 8.00（命中 0.04；低优减半）。同页其它：Seed 2.1 pro 6 / 30，Seed 2.1 turbo 3 / 15，Seed 2.0 lite 0.60 / 3.60（≤32K），Seed 2.0 pro（Retiring）3.20 / 16，Seed-Evolving 3 / 15；Kimi K3.1 Pro 13 / 68；GLM-5.4 与 5.2 8 / 28，GLM-5.3-Flash 0.80 / 2.80；DeepSeek V4.1 Flash 高峰 2 / 8、空闲 1 / 4（命中 0.02），经济版 0.80 / 3.20（空闲）。媒体：Seedream 5.5 0.13–0.52 元/张、5.0 pro 0.30–0.60、5.0 flash 0.12、4.0 0.20；Seedance 2.6 70 元/M token（720p，缓存 42）、2.6 flash 31/19（限时 8 折）、2.5 70/42、2.5 flash 46/28、2.0 46/28、2.0 fast 37/22、2.0 mini 23/14；Seed-Audio 1.5 1.00 元/M token。网关定价建议 = 按官方牌价平进平出（与 DeepSeek V4.1 Flash ¥1/¥4 同口径），免费模型仍是 GLM 5.3 Flash。burrow 先上 burrow-test（chat 链三跳 + ALLOWED_MODELS，各探 pong + /quota 核扣费，回报对外模型名），过了再 prod（主人一句话）；ggai 侧 2.0.2 加进模型列表（工作台最多 4 个，默认不变） **burrow-test 已上（PR #403 → r93d0e96）**：对外模型名 = 方舟 id 本身（`doubao-seed-2-1-lite-260915` / `doubao-seed-2-2-turbo-261215` / `doubao-seed-2-0-mini-260428`，网关无别名层）；chat 链尾三跳 named_only，价 lite 0.80/2.70、turbo 3.00/15.00、mini 0.20/2.00（≤32K 档），ALLOWED_MODELS 已加，迁移自动种入 provider_routes（DB 已核，无需 PUT）。流式 pong：lite 200 / 首字 3.15 s / 54 in 24 out；turbo 200 / 3.33 s / 59 / 25；mini 200 / 1.86 s / 41 / 27。扣费：quota used 0 → 334 = 57 + 256 + 21，与 ratio × usage 逐边 ceil 一致（gateway-routes.md §3.11）。**prod 等主人一句话**（set env + 重启） | burrow（prod 待主人）+ ggai（App 2.0.2，已拿到模型名） | burrow-test 已过，prod 待主人 |
| **匿名设备用户（Notes，gg.ai.notes，2026-12-22 提出，待主人批）**：ggid 现无此能力（仅审计 actor 类型有 anonymous）。建议契约：`POST /api/v1/auth/anonymous {device_id, platform, client_id}` + `X-Tenant-ID` → `{sub: anon_<ulid>, access/refresh/ID token}`，每个 device_id 幂等对应一个 `is_anonymous=true` 的用户，刷新走现有 `/oauth/token`；首次 SIWA 后 `POST /api/v1/auth/social/provision {state, action: "adopt"}` 带匿名会话 Bearer → 原地转正（写 Apple 身份与邮箱、清 is_anonymous、**sub 不变**）；Apple 账号已有 ggid 账号仍回 `already_linked`，可选 `bind`。SDK 同期加 `GGIDAccountChoiceAction.adoptAnonymous(bearer:)`，续接同 create。滥用靠每设备 / IP 限速；匿名 sub 能否换 burrow key 由 burrow 定。creator 已按此契约写客户端（上线前回退 `action: create`）。**Notes client 已建**：`gcid_dzOxfoKZNSFe7Nv_8n7QZg`（public PKCE，authorization_code + refresh_token，回调 `gg.ai.notes:/oauth/callback`，native 已开、仅 SIWA；Apple connector native_apps 已映射 gg.ai.notes） **主人拍板（2026-12-22）：做。** 契约微调：`sub` 为标准用户 UUID（不造 `anon_` 格式），ID token / userinfo 带 `is_anonymous`，adopt 后 sub 不变；匿名用户可仅凭 Bearer 删除账号。creator 已按契约写客户端（上线前回退 `create`），并要求 SDK 的 `GGIDAccountChoiceAction` 加 `adoptAnonymous(bearer:)`。**SDK 侧已完成：PR #1062**（分支 r279-anonymous-sdk，`swift test --filter GGIDClientTests` 132 过 0 败，ggid_dev 复跑一致）；发现 `sdk/swift-ui` 在主干基线上就编不过（`GGIDAuthStrings.swift:270` 的 GGIDError switch 漏 `.appleSignInUnavailable` / `.emailTaken` / `.reauthenticationRequired`，与本次无关，待另修）。后端（分支 r279-anonymous-users）**第一段已完成**（迁移 086 `409f1bea8`；oauth `4bd76fe21`：`urn:ggid:grant-type:auth-ticket` 服务端换 token + access/ID token、/userinfo、introspection 带 `is_anonymous`；auth `14a720420`：`POST /api/v1/auth/anonymous`；文档 `0f532d366`）——子代理两次被熔断 / 上下文撑爆后拆成小段带锚点重派才做成。契约出入（已告知 creator）：device_id 8–128 可打印 ASCII 不含空格；未知 / 非 public client → 404；429 带 retry_after 60。真实路径坑：网关 publicPaths 必须加该端点（已加）。ggid_dev 复跑：go build 过，oauth/auth/identity/gateway 22 包测试全过；整仓 7010 测试 0 败（gateway router 需 GGID_ENV=test，旧门槛）。DB 层的 SQL 只有可选的 DB 测试覆盖（本机无库），**上线前要在 burrow-test 等价的测试环境走一遍真实路径**。**后端第二段也完成**（`7a6dc4ce7` adopt：Bearer 走既有 JWT 校验、是否匿名从数据库行读、单事务原地转正、sub 不变、401 时保留 state 供刷新后重试；`edd592691` 匿名删除仅凭 Bearer + confirm，并释放设备位；`15761f38f` 文档）。ggid_dev 复跑：`go build` 过，`GGID_ENV=test go test ./...` ok=74 / fail=0。**后端 PR #1063、SDK PR #1062 已开，待评审；发版前硬门槛：迁移 086 + 带库的可选测试（GGID_TEST_DATABASE_URL）在测试环境跑一遍，并走真实路径（匿名 → 刷新 → SIWA → adopt 同 sub → 删除后可再开）**。契约最终形状已发 creator。**带库验证已做**：一次性 Postgres 18 跑全部 80 个迁移（086 含），用受 RLS 约束的应用角色连接——匿名签发 / adopt / 匿名删除相关的 10 个 DB 测试全部通过（`35acb3bc5`…`1ff9e0833` 把匿名签发的测试改为按租户造数据 / 读行，才能在应用角色下跑；我中途推过一次缺 pgx 导入的编译失败提交，`6c276dade` 立即修正）。**部署层查出一个上线即炸的坑并已修（`6d45ab46c`）**：helm 只给网关设 `OAUTH_SERVICE_URL`，auth 容器会退回默认 `http://oauth:9005`（k8s 里叫 `ggid-ggid-oauth`）→ 匿名签发全 503；已给 auth 加同名变量（渲染核对：网关与 auth 都是 `http://ggid-ggid-oauth:9005`），oauth 入站 NetworkPolicy 模板也放行 auth（生产目前 networkPolicy.enabled=false，无策略资源；启用后渲染核对通过）。helm lint 过。**未做**：整套服务起起来走 HTTP 真实路径（本地无全栈 harness）；adopt 需要真实 Apple 登录。**发版计划**：合并 → 生产部署（迁移 086 由 db-migrate job 跑）→ 用一次性 device_id + Notes client 对生产走匿名 → 刷新 → /userinfo → 删除 → 再匿名；adopt 由 creator 的 App 在模拟器上用测试身份首跑，App 发版前完成 | ggid（ggid_dev） | 代码 + 带库验证完成（PR #1063），待评审；真实路径在生产部署后走 |
| 网关等上游首字期间给客户端发 SSE 心跳——慢模型首字慢不再被 Cloudflare / 中间层 / 客户端的空闲计时器切断；ggai 的根治请求。**burrow 已设计、我已点头（2026-12-21）**：不能全局开（网关现在在上游应答后才写状态码，上游 429/5xx 原样变 HTTP 状态 + Retry-After，是各端重试逻辑的契约），做**客户端声明式**增量——请求带 `X-Burrow-Heartbeat: 1` 时，网关过完自身闸门立刻回 200 + text/event-stream，每 10 秒一个 `: keep-alive` 注释行直到上游首字；首字前上游失败 → 带内 `data: {"error":{"error":"UPSTREAM_UNREACHABLE","message":"…","retry_after":5}}` 后关流（与 HTTP 版同一个 error 对象）；网关自己的拒绝（401/403/402/400）仍是 HTTP 状态；不带头一切照旧；首字之后的「流中卡住」心跳不动 | burrow（下一个后端版本，先 burrow-test；上 test 前给出带内 error 的名字全集并写进文档）+ ggai（**已做完 8ddb670**：lane 请求加头；带内 error 按名字映射到 HTTP 孪生入回队列重试——RATE/LIMIT → 429、UNREACH/UNAVAIL/TIMEOUT → 502、QUOTA → 402、AUTH → 401、不认识 → 终态，`retry_after` 按秒等；SSE 解析器跳过 `:` 注释行，keep-alive 字节重置 90s 看门狗；拿到真名全集后把正则改成精确表）。**契约已给（burrow）**：首字前的带内 error 是一个 SSE `data:` 事件后流结束，前面一行 `: burrow-error status=<n>`；对象 = HTTP 孪生的同一 JSON + `status`（孪生状态码）与 `class`（网关分类：rate_limited overloaded network server_error auth quota model_not_found bad_param content_policy client_error，`none` 只在无法分类时出现），`retry_after` 只在孪生带 Retry-After 时出现；**按 `status` 映射，不按 `error` 名字**（`error` 多为上游原对象）：429 → rate_limited、5xx → 可重试、402 → 配额终态、401 → 鉴权终态、400 类 → 终态；网关自己写的 `error` 名只有 UPSTREAM_UNREACHABLE（502，retry_after 5）/ upstream authentication failed（502）/ UPSTREAM_ERROR（status 同上游）。三种注释行解析器忽略即可：`: keep-alive`、`: burrow-provider=<p> model=<m>[ fallback=N]`（首字前一行——带头的请求拿不到 X-Burrow-Provider/Model 响应头，200 已先提交）、`: burrow-error status=<n>`。首字之后无心跳、无带内 error。文档 docs/streaming-heartbeat.md。**ggai 已按精确契约改完（4fcac69，叠在 8ddb670 上）**：带内 error 按 `status` 映射（与状态行同一套规则），`class` 读入暂只记录，`error` 字段（上游原对象或字符串）只当 message；三种注释行连放在 data 事件前的测试跑过；cf-ray 从 200 响应头取并带进 error message。连接丢失策略（处置 ③）：**首字之前**丢 → 回队列重试（QUIC 空闲那类路径问题不该让 lane 直接死）；**已有文字之后**丢 → 终态（从头再生成会抹掉读者看到的半截答案，交给 Try again）；RN 的 XHR 拿不到原生 URLError 码，记不了 -1005/-1001。**缺口已补（7f8547c）**：那次 20 秒的 QUIC 切断在 App 里是平台的超时事件（xhr.ontimeout，"The model took too long."），不是「连接丢失」事件，4fcac69 的规则拦不住它；现按时钟区分——平台超时在 90 秒空闲上限之前触发，不可能是模型慢（看门狗未到点），只能是路上死的 → 记为连接丢失，首字前回队列重试（1s、2s，最多两次）；到 90 秒才触发的仍是「模型太慢」终态；有字之后丢线仍终态。于是心跳上线前 4.7 Flash 慢首字的表现：20 秒被切 → 重发 → 再切 → 重发 → 仍切才以 "The network did not answer." 失败。心跳上 burrow-test 后跑一轮 4.7 Flash 慢首字验证（HTTP/3 不会按主机名关，见下）。**burrow-test 可测（镜像 rd84014f，PR #383；文档 docs/streaming-heartbeat.md #384）**，burrow 用探测 key 验过：不带头一切照旧；带头 + glm-4.7-flash 沉默 40 秒——keep-alive 在 +10.8 / +20.8 / +30.8 s，+40.5 s 一行 `: burrow-provider=zhipu model=glm-4.7-flash`，然后原样转发，正是 21:11 那个场景、活过了 20 秒；上游 429 → HTTP 200 + `: burrow-error status=429` + 带内 `{"class":"rate_limited","error":{"code":"1305",…},"status":429}`（无 retry_after）；access 日志记 `status=200 … inband=429`。观察：XHR 的 HEADERS_RECEIVED 在第一个 keep-alive（+10 s）才到——路径上的隧道把响应头和首个 body 字节一起送。已通知 ggai 装包跑那一轮；**prod 等主人一句话**——**已上 prod（rd84014f，burrow 称主人批的）**。ggai 装包前的两点 burrow 已确认：主机名就是 auth-test.ggcode.dev（auth 61）与 llm-test.ggcode.dev/v1（llm 56）；ggaichat.simulator 已在 burrow-test 的 test_identities（随 6 条一起种入，绑 gg.ai.chat，unlimited、日上限 2 亿）。另：burrow 在 prod 复测时查清 **网关的 HTTP 502 JSON 会被 Cloudflare 换成它自己的 HTML 错误页**（无 Retry-After）——19:36 那页 HTML 的来源，不是智谱；目前会走这条的只有熔断开着时的 named-only 502（网关闸门阶段、早于 200 提交，带头也是 HTTP 502）。burrow 准备把这一种也改成带内（status 502、retry_after 5），先上 burrow-test——**已上 burrow-test（r5e836d2，PR #386；auth 62、llm 57）**：点名模型「暂时不可用」对带头的请求现在是带内 `{"error":"UPSTREAM_UNREACHABLE","message":"model temporarily unavailable, retry","status":502,"class":"network","retry_after":5}`，不带头仍是 HTTP 502；burrow 复现 4.7 Flash 两次 429 后熔断打开 → 带头请求 0.9 s 收到该对象（access 行 inband=502）。**这一条已随 rbc78d93 上 prod（11:39:58 CST，主人批的「prod 切」）**。**ggai 对 prod 跑了三轮（带头的包 c0550a8）**：A 三条 lane 全部完成（首字 3.5 / 2.2 / 2.0 s，没用到 keep-alive）；B 单条 4.7 Flash 慢首字 prompt → 带内 429（智谱 1302），但 App 判成终态——ggai 自己的解析 bug（到 `error` 里面找 status/class/retry_after，而契约是 data 顶层），**已修 8b26a74**（按顶层读、兼容嵌套；测试用两种真实形状）；B2 修后的包：带内 429 → Queued 1 s → 重试 → HTTP 502（Cloudflare 的 HTML 页，named-only 熔断那一种，prod 还是 rd84014f）→ 2 s → 再试 → 502 → 终态，约 18 s，按契约都对；App 本来只看 status，任何 502 都重试，无需再改。慢首字（>20 s）这三轮都没碰到（智谱当晚要么 2 s 出字要么直接 429）；已请 burrow 核 B 那条的 access 行（cf-ray a6d890c6498e5788-FRA 是否 inband=429）。ggai 接着装 burrow-test 包（r5e836d2）跑同样两轮——**卡住（待 burrow 查）**：带头的包 3cd19ac（`GGID_SIMULATOR_GATEWAY=test` 模拟器构建，bundle 里只有 llm-test / auth-test）上，auth-test `/auth/token` 换 key 200，但 `POST llm-test/v1/chat/completions` → 401 `{"error":"API key expired or invalid"}`（重置钥匙串后的全新登录同样；cf-ray a6d8b1b50aa70158-LAX / a6d8b5d10f990158-LAX / a6d89c583eec0914-LAX / a6d8a32e5ff53078-LAX），而同一把 key `GET llm-test/v1/quota` → 200（Free left 200,000,000 / 200,000,000）；ggai 猜两条路由落在不同服务（auth 62 vs llm 57）、keyset 不一致或 llm 侧 subjectGone 为真；已请 burrow 看这几个 cf-ray 的 Validate 结果，心跳在 burrow-test 上因此未验证到。ggai 顺手修的三处 App 侧问题：带内 error 顶层读（8b26a74）；lane 收到网关 401 → 作废 key 立刻重发一次、再 401 才终态（3696c96）；换到 key 后写钥匙串失败不再让 lane 失败（3cd19ac，同一进程第二次写 Keychain 会失败）；jest 108 全过。**心跳在 prod 端到端验证通过（01:53:56，包 3cd19ac）**：GLM 4.7 Flash 单条 lane，24 点谜题逼长推理——200 已到、正文没来、keep-alive 在走，**82.7 s 出首字** → 90.3 s 完成，8,005 output tokens；以前这种首字 ~20 s 就被路径掐断（QUIC 空闲回收），现在平台 60 s 的默认超时也早过了——每 10 秒的 `: keep-alive` 既喂了中间设备也重置了 App 90 s 的 watchdog。同包另两轮：三条 lane（pong）DeepSeek 3.5 s / GLM 4.7 2.5 s / GLM 5.3 2.8 s 全部完成；单条 bat-and-ball 6.7 s 首字、420 out。已请 burrow 对 prod 日志（应 8 个 keep-alive +10.8 … +80.8 s 再转发 data，用量记 is_test）。**结论：21:11 那类「慢首字被切」已根治（对带头的客户端）**；带内 502（熔断）那一条已随 rbc78d93 上 prod（见上）。**burrow-test 的 401 已查清——是 ggai 自己的错，不是 burrow 的 key 校验**：脱敏抓包（模拟器构建新增 `src/simulator/captureHttp.ts`，记每条 XHR 的 method/url/请求头（Authorization 只留前缀）/请求体（token、password 只留前缀）/status/响应头含 cf-ray/响应体开头，写到 Documents/modelora/simulator-http.json，商店包打不到）显示 lane 拿着 auth-test 签的 key 打到了 **prod**（`POST llm.ggcode.dev/v1/chat/completions → 401`）——`src/kernel/providers/index.ts` 的 plus provider 里还写死着一份 prod 主机，与 session 的常量是两份，Metro 开关只换了 session 那份（之前 bundle 里 grep 到的 1 处被当注释放过了）。修法 773498b：网关主机只在 `src/kernel/hosts.ts` 一处，provider 也从它取；Metro 对 kernel 里任何 `./hosts`/`../hosts` 的 import 都换；加测试扫 kernel 源码，`ggcode.dev` 出现在 hosts.ts 之外就红。**修后 burrow-test（r5e836d2）两轮都对**：单条 GLM 4.7 Flash（bat-and-ball）→ 200，65.8 s，响应体开头 **6 个 `: keep-alive`** 然后 `: burrow-provider=zhipu model=glm-4.7-flash` 再 data，首字 67.7 s（cf-ray a6d8f0aefc05d260-FRA；响应头 date 比请求晚 11 s，与 burrow 的观察一致）；三条 lane（pong）09.67 / 10.65 / 11.65 s 错开全 200，首字 1.8 / 2.8 / 1.8 s；/quota 200（testIdentity:true，200,000,000）。教训：**「模拟器包隔离」只 grep 主机名不够，同一主机的第二份拷贝会被当成注释放过——要让主机只有一处定义并用测试守住**。带内 502（熔断）客户端侧这轮没碰到（网关侧 burrow 已在 burrow-test 复现，客户端按 status 处理与带内 429 同一条路径、已验证） | 已完成 |
| 查 Cloudflare 日志：21:11:17–21:11:39 到 llm.ggcode.dev 的那条请求是谁在 ~20 秒关的——**已查清（homeops，只读）**：边缘记 499（客户端在源站应答前关闭）、源站状态 0；那条走 HTTP/3（QUIC/UDP）、境内 → 法兰克福节点；CF 没有任何 20 秒计时器（主动关会记 524/522/520，24 小时一条都没有），zone 设置全默认、12 月以来无人改过，llm.ggcode.dev 是 proxied CNAME → Cloudflare Tunnel → burrow-llm。定性：等首字的 ~20 秒里 UDP 流没有任何包，运营商 NAT / 中间设备对 UDP 空闲映射 20–30 秒就回收，QUIC 连接就死 → 客户端关闭。同一分钟两次重试立刻成功（200/200） | homeops | 已完成 |
| 止血：关 HTTP/3（iOS 回落 HTTP/2/TCP，TCP 空闲映射通常几分钟）——**per-host 做不到（homeops 复核 21:42）**：Cloudflare 的 Configuration Rules 不含 http3（API 拒绝），只有 zone 级开关，会影响 ggcode.dev 下全部主机名（download / api / gg-privacy 的 11 个自定义域 / debugagent / gateway …）；burrow 的「可以关」只授权了 llm.ggcode.dev，故零改动，llm 仍宣告 alt-svc: h3。现在只剩：(a) 等声明式心跳（治本，burrow 下一版）；(b) zone 级关 HTTP/3——**需主人点头**，我的建议是不拉（心跳已在排，影响面太大、收益只剩这段时间）；(c) 不动。期间 App 侧「首字前连接丢失 → 回队列重试」是唯一防线 | 主人（(b) 可选项）/ burrow（(a)） | (a) 进行中；(b) 待主人 |
| 决定（不急）：`glm-4.7-flash` 要不要加回退 hop——现在「点名才走、没有回退」（主人 12-17 定的），智谱按上游 key 限流；**ggai 19:52 复测证明即使它单独在 t=0 发也吃 429**（不是 App 三条 lane 挤出来的），App 侧重试 + 错开已做完，真解只剩这里：加回退 hop，或提高那个 key 的限额 | 主人 | 待定 |
| 建测试账号：`make-simulator-account.py`，凭据写本机 `~/.secrets/ggid/<username>.json`（600），清单发 burrow 登记 | ggid | 已完成（8 个，2026-12-21，第 11 节） |
| 测试身份表 + bundle 绑定 + 标志位无限量 + 日上限 + 报表剔除 + 告警；`POST /admin/entitlement` | burrow | 可行；排在其审核规则项目之后，一个 PR 上 burrow-test，prod 由主人定 |
| 各应用：开发构建里调用密码登录、凭据放本地配置 | 各接入团队 | 各自约半天 |
| Modelora / Doodra：构建期开关 + 界面入口 + 从 ggid 仓 `sdk/react-native` 重新 `npm pack` 替换 vendored 副本（两边 dist 现在逐字节一致） | ggai | 各约半天 |
| VirtualCourt：`PlusAuth.init` 加 deviceId 参数（只在测试构建经 `VC_PLUS_DEVICE_ID` 注入） | VirtualCourt | 十来行 + 一条单测，账号建好前做完 |
| Debug Agent：测试钩子里加密码删号（SDK 已有 `deleteAccount(password:)`；不加就继续跳过） | Debug Agent | 半天以内 |
| Android / Windows 终端用户 SDK | 以后立项 | 另估 |

## 9. 待确认（发给每个接入方的问题）

1. 你用哪个 SDK、哪些平台、哪些登录方式（SIWA、Google、托管登录、passkey）？
2. 在模拟器或自动化（截图、UI 测试）里，你的流程被哪些"需要真机或人工"的步骤卡住？请列全，包括 ggid 之外的（内购、推送、Face ID 等）。
3. 按本方案改造后，这些卡点是否都能绕过？哪些不能？
4. 你需要的形态：只在测试代码里可编程登录，还是界面上也要一个开发用的登录入口？是否需要我提供测试账号？

追问（来自 burrow 2026-12-21 的答复，已发给相关接入方）：

5. （VirtualCourt、周易·命理）你的应用是只看余额，还是要读订阅字段（plan / period）？后者充余额不够，要 burrow 评估「管理员授予订阅」，需主人批。——两家都已回：都只看余额，功能上不需要；VirtualCourt 想用 lifetime 授予测「8 台设备上限 + 日额度」那条，不急。
6. （VirtualCourt）你的测试构建能不能把 deviceId 写死（SkillsGen 的做法），不随模拟器 UDID 变？能的话设备上限那一条就闭合了，burrow 不必放宽。——已回：能（`VC_PLUS_DEVICE_ID`），闭合。
7. （ggid 自己核实）Debug Agent 报告登录服务每账号每小时只放行 10 次登录、`/oauth/token` 每来源地址每分钟 30 次。——**已核实，都在代码里，不在 envoy**：前者是 auth 服务的暴力破解保护（`auth_service.go:1075–1089`，`CheckBruteForce`，在 `verifyCredentials` 开头调用，校验密码之前就计次），后者是网关令牌桶（`token_bucket.go:184`）。§4 那一行已改准。Debug Agent 12-12 实测两轮验收加两次登录就到 429，所以他们的 screenshots.sh 规定一次截图只登录 1 次。要让它能在 ggid 层静默续期，测试脚本的 authorize 要请求 `offline_access`（它的 client 在生产登记表里已登记了这个 scope，2026-12-21 核实；换码时据它发刷新令牌）——这是它脚本里的一行，不用拍板。

已登记的生产应用：GGID Console、VirtualCourt iOS、周易·命理 iOS、Debug Agent、MacSight（iPhone 与 Mac）、点播站（= v.iot2.win，mteam-api 工作区的网页应用）、LanFriends（Mac App Store）、SkillsGen（App Store）、GGAiChat（= Modelora）、GGAiDoodle（= Doodra）。burrow 的应用白名单还包含 Burrow、PocketGopher 与 ggai 团队的其余应用。creator_dev_agent 不归属这三款（已交接给 minigames_dev_agent），不在此列。

## 10. 确认记录（登记的 10 个应用全部确认，2026-12-21）

| 接入方 | SDK / 平台 | 卡点 | 改造后都能绕过？ | 缺口 / 诉求 | 回复时间 |
|---|---|---|---|---|---|
| VirtualCourt iOS / macOS | Swift `GGIDClient`（经 PlusKit 封装），一个客户端两个平台；用户名密码（含 mfaCode）、注册、SIWA；passkey 与邮箱验证码没在 app 里实现 | SIWA；沙盒内购（StoreKit Testing 验不过，现在要主人手工登录沙盒 Apple ID，模拟器一删就丢）；设备行数（每台新模拟器占一行，跑完必须解绑，12-09 挤过审核员）；沙盒购买表单上的一次点击 | **是**，前提：(i) 测试账号有密码、邮箱预验证、不登记 passkey/2FA；(ii) 内购那步用 `/admin/credit` 或一次性授予 Plus 替代，staging 和生产都要能做；(iii) 测试账号的设备上限放宽（≥20）或有按名字解绑的接口——burrow 答复不放宽、要求稳定 deviceId；候选解法是测试构建里写死 deviceId（见 3.4）——**已回，能写死**：`PlusAuth.deviceId()` 是 Keychain 里的 UUID 不是 UDID，加 `VC_PLUS_DEVICE_ID` 启动环境变量（只在测试构建读，固定值 `virtualcourt-ui-testing`），十来行加一条单测，账号建好前做完，(iii) 闭合——**已落地**：VirtualCourt 本地提交 12a3e79（PlusAuth 新增 deviceId 参数，仅 DEBUG 读、Release 永不读），PlusKit 181 过、App 单测 253 过；账号建好并充额度后，审核期结束后跑一次 LoginE2ETests 验证只占一行——**已跑通（2026-12-21）**：用 virtualcourt.simulator 在生产跑 LoginE2ETests（原生表单登录 → 额度可见）+ DeviceSlotCleanupTests（解绑 → 登出）全过，清理时「0 other row(s)」，固定 deviceId 只占一行，只登录了一次；凭据经 live_login_e2e.py 的 --credentials-file（0600 校验）注入（本地提交 7280571）。仍只真机：SIWA 自身、真实沙盒内购、真机推送——接受 | 要一个 VirtualCourt 测试账号（iOS/macOS 共用，不用审核员的 demo 账号）；只要可编程登录；Swift README 写清 MFA 分支与错误码；追问已回：只看余额（`/v1/quota` 的 remainingTokens > 0），plan / periodEnd 只用于显示，`plan == lifetime` 另影响设备上限 8 台与日额度——若主人批「管理员授予订阅」就给测试身份授一个 lifetime 测这条，不急，不批就继续 staging + 沙盒 Apple ID 跑 --lifetime——**已授（2026-12-21 20:52）**：终身，8 设备、每日 30 万，可以在生产跑 --lifetime --probe 了——**已跑通（21:14，只登录一次，本地提交 9aaaa94）**：生产网关 `/v1/quota` 每日 2 亿；plan=lifetime、日额度 300,000、deviceLimit=8；设备行从 1（固定的 virtualcourt-ui-testing）填到 8，第 9 台 403「Max 8 devices」，发明的行全部解绑、剩 1。配合中午的 LoginE2ETests，模拟器测试模式在 VirtualCourt 的流程里全部闭合；仍只能真机的只剩 SIWA 自身和真实沙盒内购 | 2026-12-21 |
| SkillsGen（App Store） | Swift `GGIDClient`（vendored），iOS 17+/macOS 14+；SIWA + 用户名密码 + Apple 令牌兜底 | 无：自动化（UI 测试、审核截图三套）今天已全走密码表单 `client.signIn(username:password:)`；SIWA 从不自动化 | **是**，已是现状；Swift 侧零改动。仍只真机：SIWA 自身、真实沙盒内购（购买→加额度的闭环没在模拟器测过）、推送（不用） | 要一个独立的 `skillsgen.simulator` 账号——现在 `skillsgen.test` 同时是商店审核演示账号和自动化账号，额度、状态、锁定互相污染。界面不要开发用登录入口（商店对隐藏/演示功能敏感）；只要可编程登录 | 2026-12-21 |
| GGAiChat（Modelora）、GGAiDoodle（Doodra），iOS + Android | `@ggid/react-native` 0.1.0 vendored（v5，`authorizeRedirect:'api'`）；iOS 只有 SIWA，Android 只有 Google connector；不用 passkey，界面不暴露托管页 | SIWA（模拟器要先登录 Apple ID + 2FA，只能人工；今天 08:03 实测登录报「账号或密码不正确」，登录后的界面都拍不了）；自动化输入：iOS 27.2 模拟器 idb ui tap 失效（dtuhidd invalidated，非 ggid 问题；绕法是对 Device Hub 窗口发真实鼠标事件，Modelora 上已验证，Doodra 待复核）；模拟器没有相机；内购页不买也能渲染 | **是**，登录可绕过，前提是 Release 模拟器包里也能触发密码登录（截图用 Release 包，`__DEV__` 为 false）；仍只真机：真实沙盒内购、SIWA 自身 | 两种形态都要：可编程（jest）+ 界面入口（构建期开关 `GGID_SIM_LOGIN=1`，商店归档编译掉）；SDK：`signInWithPassword` 同时挂 `GGIDClient` 和 `useGGIDAuth`、遵守 `authorizeRedirect:'api'`、类型化错误码；基础 scope 是否弹同意页——已从代码答：`offline_access` 会弹一次，SDK 自动批准即可；测试账号 `ggaichat.simulator`、`ggaidoodle.simulator`，凭据不走 LAN 明文；额度：Modelora 每轮调 3 个模型、Doodra 出图/出视频，日免费额度不够。**两家都接完并在模拟器上端到端验证过（2026-12-21，Doodra-iPhone16ProMax / iOS 27.2，凭据从本机文件读）**：Modelora——启动自动用测试账号登录，Settings › Plus 显示已登录、额度 1,000,000 / 1,000,000，发一轮三个模型，DeepSeek V4.1 Flash 与 GLM 5.3 Flash 都答了（网关用 GGID 换到的 key 放行；提交 d801b70 / b731c42 / d83df39）；Doodra——启动自动登录，设置页"已通过 GGID 登录"、Plus 页"免费额度剩余 3M tokens"，退出后点 AI 创作在 Apple 按钮下出现 SIMULATOR BUILD 卡片、卡片登录后直接进创作页（第一版弹层不关，已修 67ccd823；提交 9c7ef636 / 876d10c8 / 67ccd823）。商店包隔离两边都重新打包 grep 过：SIMULATOR BUILD / 测试账号字样 / 凭据文件名 / signInFromSheet 全部 0 命中，`signInWithPassword` 符号在但商店包里无人调用。两个观察：① Modelora 的测试账号第三条 lane 报 "The quota for GLM 4.7 Flash is used up"，而 Plus 页 Free left 仍是 1,000,000 / 1,000,000——**按模型的配额和身份余额是两个口径**，已转 burrow 确认，且关系到"测试身份无限量"的标志是否覆盖按模型的配额；② 模拟器测试包每台机器花一次登录（重装不花，钥匙串留着），今天两家各 1–2 次。**观察 ① 已闭环**：根因在 Modelora 的 kernel——把 402 和 429 都映射成 quota，违反网关 quota.go 的约定（402 = 额度用完、终态；429 = 真限流、瞬时）；f019f91 改为 429 → rate_limited，被限流的 lane（429 或带 Retry-After 的 5xx）按网关的 Retry-After 回队列重试（没有就 1s、2s，每次 launch 最多两次），重试用完才以 "{model} is busy right now" 失败、不再链到 Plus。复测三 lane 同发：19:39 三条都答（GLM 4.7 Flash 46s 才出第一个字）；19:36 那轮 GLM lane 是 502 + 一页 HTML——**已由 burrow 的 prod 日志查清**：19:36:45 智谱 429，19:36:47 网关自己的 502 `UPSTREAM_UNREACHABLE` + `Retry-After: 5`（第一条 429 打开了该 hop 的熔断器，两次失败开 2 分钟；模型点名才走、无回退，所以 App 重试的第二条被网关挡回）——App 的重试确实打出去了，只是撞上熔断；502 不是智谱给的。建议已转 ggai：502 `UPSTREAM_UNREACHABLE` 带 Retry-After 当作可重试，但熔断窗口内紧挨着重试无用，按 Retry-After 等再发；三条 lane 错开 1 秒最省事。19:40:41 那条成功（46 秒出首字）。**ggai 已全部落实（35203aa，叠在 f019f91 上）**：502 `UPSTREAM_UNREACHABLE` 当可重试（按 Retry-After 等，用尽后 5xx 专用句子 "{model} is not answering right now"，4xx "refused the request"，429 用尽 "busy right now"，不再出现「额度用完」）；三条 lane 按台面顺序每隔 1 秒发（`LANE_STAGGER_MS=1000`，可调），等的那条显示 Queued、stop 可取消。19:52:08 复测：错开生效，另两条都答；但 `glm-4.7-flash` 作为第一条 lane 单独在 t=0 发照样先吃 429 → 重试撞熔断 502 → 按 Retry-After 等 5s → 再 502 → 失败——**它的 429 不是 App 挤出来的，是这个时段上游 key 本身被限**，错开解决不了，App 侧能做的已做完，真解在主人那个决定（§8）。顺带：wire 上 502 的 body 被（中间层）换成 HTML 错误页，网关自己发的是 JSON；App 只认状态码和 Retry-After，没影响。**登记上线后复测（21:11:16，35203aa 的包）**：Plus 页 Free left 200,000,000 / 200,000,000、Resets 00:00——登记生效；DeepSeek V4.1 Flash 与 GLM 5.3 Flash 都答了（首字 1.5s / 2.8s）；`glm-4.7-flash` 这次既非 429 也非 502，+2s 进入 Writing 后一直没字，~21:11:38 失败——App transport 的超时事件，lane 总时长 19.8s，而 App 的空闲超时是 90s——起初以为是网关那头断的，**burrow 的日志纠正了**：网关 21:11:18.5 收到并发往智谱，21:11:39 记 `context canceled`（只在客户端连接断掉时出现；网关自己超时是 `deadline exceeded`），所以是 App 栈先断的，断时智谱连响应头都没回；网关对这个 hop 等上游响应头 120 秒、流式无总时限、无首字节 / 空闲看门狗。App 栈里另有一个 ~20s 的计时器（不是 90s 空闲超时；可能是 first-chunk / watchdog 或 URLSession timeoutIntervalForRequest），已让 ggai 找——**ggai 逐层核过，App / OS 里没有**：lane 传输是 XHR，只有「90 秒无字节」看门狗；RN 原生层 timeoutInterval = 0 → NSURLSession 默认 60 秒；同一模拟器对「沉默 40 秒再回」的本地服务能等满拿到 200；19:39 那轮 4.7 Flash 等 43 秒出首字也没被切。结论：那次 20 秒是那一条连接上的路径行为（llm.ggcode.dev 在 Cloudflare 后面：QUIC / HTTP3 空闲或中间层计时器）。ggai 已把 xhr.timeout 显式设成 90s（c2b1dc0），平台默认值不会再先切；自动化以后第三条 lane 用 5.3 Flash，4.7 Flash 单独跑。两个跟进：网关等上游首字期间发 SSE 心跳（每 ~10 秒 `: keep-alive` 注释行，重置路径上所有空闲计时器——根治）已请 burrow 评估；那条请求在 Cloudflare 侧是谁先关，已请 homeops 查——**已查清：不是 CF 关的，是 HTTP/3（QUIC/UDP）境内 → 法兰克福那条路径上的 UDP 空闲映射在 ~20 秒被回收，连接就死，客户端方向先关（边缘 499、源站 0）**；处置：声明式心跳（burrow 下个版本）+ 只给 llm.ggcode.dev 关 HTTP/3（homeops，待 burrow 点头）+ App 保留连接丢失立刻重试并记 URLError 码（ggai 自定）。这个模型首字本就慢（19:40 那轮 46 秒），burrow 建议该 lane 首字等待放到 60–90 秒或自动化换 5.3 Flash；失败的流没有上游字节，不记用量、不计费（当日 is_test 仅 DeepSeek 48 + GLM 5.3 Flash 37 两行）。App 顺手改了文案（5714869）：这种「挂住」显示 "{model} took too long to answer"，网络没通仍是原来那句。结论不变：`glm-4.7-flash` 的失败都是上游 key / 模型本身的问题，App 侧能做的已齐，回退 hop 等主人决定 | 2026-12-21 |
| GGAiAce（iOS + Android，商店 1.0.16x） | **不接 ggid**：Apple（invertase + Firebase credential）、Google（原生 google-signin）、游客（Firebase 匿名 uid）；Plus 网关走 burrow `/auth/token` 的 Apple / Google 分支 | SIWA 面板、Google 原生授权；游客模式在模拟器里是否可用未验证 | 不适用（非接入方，不在「密码登录即绕过」覆盖内；模拟器登录卡点这次改造解决不了，除非以后接 ggid SDK——ggai 不建议为此单独接） | 无 | 2026-12-21 |
| GGID Console | ggid 自家的网页控制台，不走原生 SDK | 网页自动化：托管页密码登录可无头跑；passkey 要虚拟认证器 | 不适用（不在接入方确认之列，由 ggid 自己的测试覆盖） | — | — |
| burrow 自家 App（iOS / macOS / Android / HarmonyOS） | **无 ggid SDK**；iOS/macOS=SIWA、Android=Google、HarmonyOS=华为账号 | SIWA、苹果内购、真机推送、Siri Intents | 不适用（未接 ggid；测试环境有邮箱验证码开发登录 `ALLOW_DEV_EMAIL_CODE=1`，内购和推送仍只能真机）。作为服务方：同意方案，登录链路零改动，额度与内购两条已定（见 3.4） | 无；自家 App 以后若接 ggid 再按本方案申请，只要测试代码里可编程登录 | 2026-12-21 |
| 周易·命理 iOS | Swift `GGIDClient`（vendored，基线 ggid 8d66c460），`signInMethods: [.apple]`；SIWA（SDK 原生面板）+ 用户名密码（自己的面板，consent 由 `approveConsent` 自动过）；不用 passkey/生物特征/社交连接器 | ① Apple 面板模拟器不可用——UI 测试现在用 `GG_GGID_APPLE_STEP=signedIn` 的应用内替身（内存会话，不走 ggid）；唯一走真路径的是可选测试 `testReviewAccountSignIn`（密码），但用的是 App Store 审核账号 `mingli-review`，不敢拿它跑自动化；② 内购入账（StoreKit Testing 交易本地成立，但 JWS 提交网关由 burrow 验签，测试证书验不过）；③ 自动化消耗每日免费额度；④ 非认证但模拟器没有：摇一摇、罗盘朝向、相机；无推送 | **登录能绕过**（Swift SDK 已有 `signIn`，面板在用；拿到独立测试账号后所有流程都能用真会话，替身只留给 Apple 面板的界面检查）。内购入账不能靠登录绕过——burrow 已选充额度。**追问已回**：付费阅读只看 available = 免费余量 + balance + 阅期余量，plan / period 只用来显示「当前阅期」一行，没有也不影响功能，所以**不需要「管理员授予订阅」**；接受每个测试身份 50,000,000 tokens、幂等键 `sim-test:mingli:<sub>`、用完再申请不自动续 | 要 MingLi 专用测试账号（`mingli.simulator`，有密码、不登记 MFA/passkey，凭据走 `~/.secrets/ggid/`）；要 burrow 给这个身份充额度（burrow 已答复：账号发放时用 `/admin/credit` 充，金额等主人定）；可编程登录就够，不要开发用登录入口；摇一摇/罗盘/相机仍只能真机 | 2026-12-21 |
| Debug Agent（SRE Friends，iOS + Mac；网页端 + 六个命令行 agent） | Swift `GGIDClient`（内置拷贝自 r266-native @ 8521fe3bb，`app/Vendor/GGIDClient`）；产品界面只有「通过 Apple 登录」；网页端走托管页（密码 / 通行密钥）+ 设备码由 App 代批；命令行 agent 只拿网关换来的 bk_ 密钥 | Apple 面板模拟器不可用；应用内删号走苹果面板再做一次本人证明（`AppModel.swift:351`），自动化一直跳过；扫码 / 通用链接模拟器收不到（非认证）；登录限流（每账号每小时 10 次、`/oauth/token` 每来源地址每分钟 30 次，设备码轮询也占）；无内购 / 推送 / Face ID / App Attest | **是**：App 登录（内置 SDK 已有 `signIn(username:password:)`，`GGIDClient.swift:120`；今天脚本 app/scripts/ggid_testhelper.py 走 verify → auth_ticket → authorize(PKCE) → token 已能跑，改后应用内也能）、批准网页登录、换会话、刷新、设备管理、bk_ 密钥；删号能但要在测试钩子里加密码删号（SDK 有 `deleteAccount(password:)`，半天，不加就继续跳过）；不能：SIWA 自身、Apple 身份账号特有的「新建还是绑定已有账号」分支（App 里登录进来的都是 Apple 身份账号）、真实扫码 / 通用链接 | 只要可编程登录（测试钩子调 signIn，或继续脚本代登录 + 会话文件）；不要界面入口；不需要新测试账号（已有 `~/.sre-friends-test-account`，权限 600）；服务端、SDK 零改动；登录限流已定位（见第 4 节）：一次截图只登录 1 次；他们的测试脚本 authorize 时没请求 `offline_access`，所以拿不到 ggid 刷新令牌（访问令牌 15 分钟）——生产登记表里它的 client `gcid_mQTvAe5QBsuusfRwCedlgw` 其实登记了 `offline_access`（2026-12-21 核实，更正它和我之前的说法），已改并实跑验证（debug-agent-commercial 3777f98：授权请求带 offline_access，首次回 consent_required 时访问一次 consent_url 即批准；对生产测试账号拿到 refresh_token） | 2026-12-21 |
| PocketGopher iOS / Mac / Android | **不接 ggid**：iOS/Mac 走 SIWA → burrow `/auth/token` 的 Apple 分支，Android 走 Google 分支；仓里没有 ggid SDK/调用，也没有接入计划 | 只有 SIWA 自身（模拟器弹不出 Apple 面板）；推送不涉及 | **是**（与本方案无关）：Debug 构建用 `-fakeSignedIn 1` + `-authBaseURL` 绕过（mock 网关，或 burrow 给模拟器 deviceId 签的一次性会话）；真机链路（SIWA → 设备绑定 3 台 → 401 解绑）只在真机验 | 无。若以后主人决定让 PocketGopher 改走 ggid 密码登录，再按规范 §1.3 登记 | 2026-12-21 |
| MacSight（= Deskora；iOS + macOS，同一客户端 `gcid_XGqGPYphGY9Xr8-aaSxzcQ`） | Swift `GGIDClient`（vendored sdk/swift/v0.2.1 @ e877594，未改一字）；应用里只有 SIWA（`signInMethods: [.apple]`）；登录在产品里可选（匿名也能配对与会话，登录只加设备列表、中继资格、Plus）；不消耗 burrow 模型额度 | SIWA 面板（模拟器不可用，回退浏览器流程要人工）；中继路径要 Mac 主机端登录（无账号答 NO_ACCOUNT，今天只在主人真机验过）；删号走苹果面板再证本人；Face ID 提示（已用 `--sample-biometrics` 替身绕过）；内购（唯一商品 plus.monthly，JWS 交 `/iap/receipt` 由 burrow 验签不过——**它的 Plus 不在 burrow 余额里，是 Deskora 服务自己记的订阅**，`/admin/credit` 对它没用）；相机扫码；真机麦克风 / 本地网络提示；macOS 钥匙串：无 application identifier 的沙盒构建写入 -34018，会话存不下 | **是**，登录能绕过且全在它这边：封装层接出 vendored 的 `signIn(username:password:)`、协议与 AccountService 加口、只在 DEBUG / UI 测试构建读的启动参数从本地文件取凭据，约半天；删号改用 `deleteAccount(password:)`（改一行）；中继自动化随之为可能（前提：带 identifier 的签名构建，或把内存存储口子露给测试）。内购记录到生产不能绕；要在模拟器看到「Plus 生效」需 Deskora 服务侧一个仅限测试身份的管理员授予（现在没有，可加，它自己的活）。只能真机：SIWA 自身、真实沙盒内购、Face ID 真实提示、扫码 | 只要可编程登录，不要界面入口（启动参数只在 DEBUG 读）；要一个 `macsight.simulator`（iOS 与 Mac 共用），凭据走 `~/.secrets/ggid/macsight.simulator.json`；deviceId 能写死（固定模拟器 + 可选固定密钥）；Swift README 补 MFA 分支与错误码（同意 VirtualCourt）。已答：它的 client 登记 scope 含 `offline_access`（生产登记表核实，16 条刷新令牌 / 3 条活）。**已接好并实测（2026-12-21）**：`signIn(username:password:)` 只在 Debug 构建里、凭据只从文件读（启动参数 `--test-sign-in=<path>`，Release 二进制核对不含）；模拟器对生产的真实路径（AccountTestSignInUITests）：首次启动 `POST /auth/token` 200 → 设置页显示已登录；第二次启动只有 `/auth/refresh` 200、日志 "nobody logs in again"——一次运行只登录一次，续期走刷新令牌。两次误触续删（14:04、16:23，记入备查）：iOS 单元测试在共享钥匙串留下 deletion_pending，应用下次启动登录时先执行了 Deskora 侧的 `DELETE /mirror/account`（204），`macsight.simulator` 在 Deskora 服务侧的空账户被删两次（下次登录重建）；**ggid 侧未受影响**——已核：`status=active`、`deleted_at` 为空、`updated_at` 仍是建号时刻，且不带密码的删除在 ggid 要 Apple 面板而失败。MacSight 已修：测试类 tearDown 清钥匙串；密码登录续删时带同一密码作 ggid 的证明（`deleteAccount(password:)`）——注意这以后真的会删 ggid 账号，测试构建里若再有陈旧的 deletion_pending，`macsight.simulator` 会被真删（见 §11.1 的重建办法）——**已闸住（同日）**：两端 App 的测试账号路径在 `signIn(username:password:)` 之前先 `abandonPendingDeletion()`（不论待定删除处在哪个阶段，含"服务与网关已删、只剩 ggid"的身份阶段），清掉 pending 标记并写日志再登录，服务侧记录由登录重建，绝不把密码作为 ggid 的证明传下去；Kit 新增 testAPendingDeletionIsDroppedWithoutAskingAnybody，iOS / Mac 各有"测试账号登录丢弃待定删除而非续完"的测试（断言 passwordDeletions==0）。真实密码用户走 Kit 仍按 README 语义带密码续删。17:04 一次 ggid network 错误（"identity service is not reached"），一分钟后恢复——**不是发布**：#1061 只是 SDK 代码与文档、什么都没部署，集群内 pod 重启数全为 0、无告警事件，是当天反复出现的那条链路抖动 | 2026-12-21 |
| LanFriends（macOS，Mac App Store） | Swift `GGIDClient`（vendored sdk/swift/v0.2.1），client `gcid_20ZoGNJbLz2Enf1OKMizow`；应用里唯一的登录方式是原生 SIWA（`signInWithApple`，`.consentRequired` 直接批准）；拿到 ID token 后换网关 key；macOS 没有"模拟器"，界面在 tart 虚拟机里跑（`scripts/vm/stay.sh`） | SIWA 系统面板（虚拟机里要登着 Apple 账号，沙盒账号是主人的；ad-hoc 签名拿不到 applesignin 权限）；设备上限 3 台（stay 每次清容器，deviceId 每次都是新的）；StoreKit 内购（3 个消耗型 token 包 + 月/年订阅，要沙盒账号和系统购买面板）；登录后的「用量/商店」页截不到。本地网络权限弹窗已自动点、通知预置，不是卡点 | **是**，登录能绕过：同一 `GGIDClient` 配置下 `signIn(username:password:)` 拿到带 ID token 的 Session，`GatewayAccount.enter(with:)` 直接可用；只需加一个测试专用入口（注入 `GGIDClient`/凭据），stay 启动前把账号写进 prefs。deviceId 照规矩写死。内购不绕（测试身份不买，用 `/admin/credit` 充）。不能绕、接受只能真机：SIWA 面板本身、沙盒购买面板 | 只要测试代码里的可编程登录，不要界面入口（商店包只露「通过 Apple 登录」）；要 1–2 个测试账号（租户 332f0d75、无 MFA、与审核演示账号分开）并充额度；想截两个订阅商品的"订阅中"额度页——这指向 burrow 的「管理员授予订阅」，需主人批。已答复：`/api/v1/auth/verify` 不带 client_id、不受 grant_types 约束，它的 client 可用；`/admin/credit` 只给余额。**已授（2026-12-21 20:52）**：月 + 年订阅在 lanfriends.simulator 上生效（年付 6000 万 / 期，到 2036-12），"订阅中"额度页可以截了；额度也已无限量、绑定 dev.lanfriends.LanFriends | 2026-12-21 |
| 点播站（v.iot2.win，纯网页：静态页 + FastAPI） | **无 SDK**：标准授权码 + PKCE（S256），`GET /api/auth/login` → 302 到 `/oauth/authorize`，后端换码、读 userinfo，会话在服务端（HttpOnly cookie），refresh_token 轮换续期；只用托管页；scope openid profile email offline_access | 托管页密码登录（普通表单，今天就能无头）；passkey（本站不要求；要测则 CDP 虚拟认证器够用）；首次登录的同意页（带了 offline_access，普通按钮，无头可点）。本站自己这侧：无人机校验、邮箱验证、2FA、设备绑定、内购、推送 | **是**，没有只能真机的点，不改本站代码。两条路：a) 无头填托管页表单；b) 票据路：`GET /api/auth/login` 后不跟随 302，在 Location 后加 `&auth_ticket=…` 再导航（Playwright `page.route`），照常到 `/api/auth/callback` 建会话 | 只要可编程登录，不要界面入口；要一个测试账号（有密码、邮箱已验证、不登记 passkey/2FA/短信）；默认登进来是访客，要测下载闸门那一级需主人在系统状态页改成家人；跑完会 logout 并吊销刷新令牌。已答：`v.iot2.win` 不在生产的 `rp_origins` 里（只有 console.ggid.dev、auth.ggid.dev），但 passkey 仪式在托管页上跑，不受影响；测试账号不豁免每小时 10 次登录。**已实跑（2026-12-21）**：用 vod.simulator 在生产走票据路（verify 200 → 带票据的 authorize 直接 302 回本站回调，无同意页 → 建会话 → `/api/auth/me` role=guest → 退出并吊销刷新令牌），只登录一次；脚本 `app/scripts/ggid_ticket_smoke.py`，凭据只从本机文件读，输出不含票据 | 2026-12-21 |

"都能绕过？"一栏的判定标准：接入方自己说"是"，并且列出的剩余卡点都属于第 7 节里承认做不到的那几类。有前提的"是"（如 VirtualCourt 的三条）算已确认，前提进第 8 节的待办，由对应的人落实；落实前这条仍是开口项。

## 11. 执行记录

### 11.1 测试账号（2026-12-21，已建）

脚本 `.ggcode/scratch/ggid-live-check/make-simulator-account.py`。凭据只在本机 `~/.secrets/ggid/<username>.json`（0600），不进仓库、不走 LAN。每个账号：邮箱 `<username>@ggcode.dev` 已标记验证；在各自客户端上用密码登录验证过一次（同意已记住）；无残留会话、无设备行。凭据文件的路径已分别通知各接入方。

| 用户名 | 客户端 | bundle（burrow 绑定） | sub |
|---|---|---|---|
| skillsgen.simulator | gcid_xa4cRZtGrjoZUAXhx9Xv_Q | dev.ggcode.skillsgen | 0c2cf9e2-f3cd-4cdd-a8af-c148166908dc |
| virtualcourt.simulator | gcid_7UHUSOQvVve3WUCtjlMJHA | gg.ai.virtualcourt | 2b5d719c-0f40-420f-ad59-f5302f71ee2f |
| mingli.simulator | gcid_hA1ToyTpUnoCMYgNk-ypqg | gg.ai.mingli | 0b2cabe5-07c4-42c7-a940-4418cea2e518 |
| ggaichat.simulator | gcid_Paxj1fmx9uEyiiCoWiZ3Ig | gg.ai.chat | 8286e22b-b517-4374-81e9-40f271ae7f04 |
| ggaidoodle.simulator | gcid_Q736Q6ZjD_OAk2x7NVOexw | dev.liop.gg.GGAIDoodle（区分大小写，burrow 核对网关绑定表后更正） | 18c10be9-d1cc-4ed6-b11e-b22463655911 |
| macsight.simulator | gcid_XGqGPYphGY9Xr8-aaSxzcQ | gg.ai.deskora（不进 burrow 登记：Plus 是 Deskora 自己的账） | 7ba6ae84-e77b-45d6-8cfb-a4775a1c099e |
| lanfriends.simulator | gcid_20ZoGNJbLz2Enf1OKMizow | dev.lanfriends.LanFriends | 72966a88-4038-4789-928e-6d3afe0a0900 |
| vod.simulator（点播站） | gcid_Zzd4CP3roVL217k4UKBYzw | 不登记：点播站不用 burrow（代码与部署配置里没有任何网关调用），账号只用于 ggid 登录 | 8b4b9f90-0cd7-4099-bc3c-b230973cd4b9 |
| xiyou-guandan.simulator（西游掼蛋，iOS，2026-12-22 新接入） | gcid_iPmfWcfm-WN4Sd51marHnQ（public PKCE，authorization_code + refresh_token，native 登录已开，SIWA-only；Apple connector native_apps 已映射 dev.ggcode.xiyouguandan） | dev.ggcode.xiyouguandan（登记行已交 guandan_dev 转 burrow） | a7ba06b3-8d48-4982-ab7d-49d00a832099 |

Debug Agent 不需要新账号（已有自己的）。清单已于 2026-12-21 发 burrow，它逐条对过网关的绑定表（issuerClients）：5 条一致，Doodra 的 bundle 大小写已更正，点播站经确认不用 burrow、不登记（不加 audience、不绑定）。登记表（无限量标志 + 绑定 + 报表剔除 + 日上限）已于 2026-12-21 20:52 随 burrow 上线写入：六个身份（skillsgen、VirtualCourt、Mingli、ggaichat、Doodra、LanFriends）无限量、各绑各的 App、每日 2 亿 tokens 兜底；MacSight、点播站不登记，仍是普通用户（100 万 tokens、3 台）。登记之前这六个也曾是普通用户。

**账号被真删后的重建**（例如某个测试构建里陈旧的 deletion_pending 触发了带密码的续删）：把旧凭据文件改名留档（`<username>.deleted-<日期>.json`），再 `python3 make-simulator-account.py create <app>`——新密码、**新 sub**（同意会重新记一次）；然后把新 sub 发 burrow 更新登记（旧 sub 注销），并让该团队重新读文件。脚本见到同名文件会拒绝，所以改名这一步不能省。

### 11.2 进行中

- React Native SDK `signInWithPassword` / `verifyMFA`、RN README、Swift README 的 MFA 分支与错误码、规范 §1.3 错误码：**已合并（2026-12-21）**——PR #1061 → `prod-source-baseline`（d0604998b）。验证：类型检查干净；15 套件 / 197 测试（新增 21）；构建通过；编译后的 SDK 在 Node 里以 `authorizeRedirect: 'api'` 对生产实登 `ggaichat.simulator`、`ggaidoodle.simulator`（各自客户端），拿到三种令牌、密码不进存储与会话、登出吊销并清空。npm 发版由主人定。
- 仓库事实：`main` 落后 `prod-source-baseline` 77 个提交（PR #1017 待主人定），近期所有 PR 都合在基线上，SDK 的 PR 也一样。
- burrow：test_identities（绑定 bundle、标志位无限量、日上限 2 亿 tokens、报表剔除、告警）+ `POST /admin/entitlement`——**已上线（2026-12-21 20:52，prod r5386c6a）**：六条已登记，两项授予已执行（VirtualCourt 终身：8 设备、每日 30 万；LanFriends 月 + 年：年付生效，6000 万 / 期，到 2036-12）；burrow 自验错误 App → 403、自己的 App → 200（当日 app_mismatch 2 是它的探测）。ggai 复测第三条 lane 中（错开发送 + 502 `UPSTREAM_UNREACHABLE` 按 Retry-After 重试）。
- 一个已查清的假警报：Modelora 测试账号的 "GLM 4.7 Flash used up" 不是网关配额，是智谱对 `glm-4.7-flash` 的 429（prod 18:30:44 `llm-route: provider=zhipu model=glm-4.7-flash status=429 class=rate_limited`，三路并发打到同一个上游 key）；这个模型「点名才走、没有回退」（主人 12-17 定的），429 原样回到 App。那个 hop 定价为 0，所以 Plus 页的 Free left 没动是对的。登记不改变它；已让 ggai 把第三条 lane 错开几百毫秒或退避重试。
