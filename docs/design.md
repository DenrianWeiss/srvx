# srvx 设计目标

本文记录长期设计和验收目标。当前可用功能见[项目首页](../README.md)和[协议说明](../rpc.md)。

## 发现与连接的设计目标

1. 局域网自动发现，跨网段或禁用组播时支持手动指定地址和端口。
2. 按网络策略通过成员确认、邀请凭据或显式启用的局域网自动加入完成入网。被移除的身份需人工批准。
3. 设备间双向认证，自动交换成员列表。优先直连，失败后可经过一台显式启用中继的网内设备。外部接入与 NAT 穿透预留插件接口，项目不提供公共服务。
4. 连接目标设备后按需查询服务，协商版本、能力和服务类型编码。按授权建立会话。按服务分别检查发起者、目标、动作、资源、有效期和撤销代次。任务 ID 可选。
5. 流支持背压、超时和取消。断线后通知调用方，恢复时重新检查身份与授权，按操作 ID 查询未决结果。恢复连接不会自动恢复 riox 的输入租约。

### 局域网发现

复用 [mDNS](https://www.rfc-editor.org/rfc/rfc6762.html) 和 [DNS-SD](https://www.rfc-editor.org/rfc/rfc6763.html)。同机多个 srvxd 优先共用操作系统的发现服务，分别注册各自的网络监听端点，避免每个应用自行监听组播端口。

- macOS 使用 [Bonjour](https://developer.apple.com/library/archive/documentation/Cocoa/Conceptual/NetServices/Articles/faq.html)，Windows 桌面使用系统 DNS-SD 的 [注册](https://learn.microsoft.com/en-us/windows/win32/api/windns/nf-windns-dnsserviceregister)和[浏览](https://learn.microsoft.com/en-us/windows/win32/api/windns/nf-windns-dnsservicebrowse)接口，Linux 优先通过 D-Bus 使用 [Avahi](https://avahi.org/)。
- 继续公告 `_srvx._tcp.local.`。当同端口的 QUIC 监听可用时，TXT 增加 `quic=1`，兼容原有设备。SRV 指向主机和端口，TXT 只携带发现协议版本等必要信息。公告中不含成员表、应用服务、密钥或本地别名。
- 每个实例使用可区分的公告名称。名称冲突时调整公告名，保持设备显示名不变。发现结果只提供候选地址，认证后按网络和设备身份合并不同网卡或传输发现的同一实例。
- 系统发现服务不可用时，srvxd 回退到内置 Go mDNS 实现。每个实例同一时刻只启用一个发现后端。网络禁用组播时仍可手动连接。公告消失不触发成员移除。

## 接口与传输的设计目标

常规构建避免引入 Protobuf、gRPC 及其代码生成工具。应用只依赖 srvxc，守护进程的网络库和平台发现库不进入客户端链接依赖。

| 层次 | 设计 |
| --- | --- |
| 本机 IPC | macOS、Linux 使用 Unix 域套接字，Windows 使用命名管道。按系统用户与应用权限检查请求，区分本机端点和网络监听地址 |
| 管理消息 | 采用 [MessagePack-RPC 二进制控制协议](../rpc.md) 承载请求、响应和事件。协商协议版本，约定请求 ID、错误码、取消、订阅游标和消息大小上限 |
| 数据 | 使用独立二进制帧传送流和数据报，保留数据报边界。9P 保留现有线协议，实时媒体由 riox 协商 |
| 跨设备传输 | 首选 QUIC，备用 TCP + TLS。切换传输仍须完成对端认证，自动以可靠有序方式传输数据报并保留边界。验证控制消息与大流量并发时的取消延迟 |
| 客户端 | srvxc 用纯 C 实现，Swift、C# 等通过 C ABI 接入。版本化头文件使用固定宽度整数、不透明句柄、显式释放。销毁前停止事件投递，UI 回调切换到主线程 |

## 完整版本验收目标

- 不安装 srvxctl、riox、PortLink 或 SSI Runtime，两个应用分别携带 srvxc 连接同一个 srvxd。一个应用退出不影响另一个的会话。
- 在三端分别验证同机多实例、同名设备、多网卡、系统发现服务缺失时的内置后端回退和禁用组播。测试显式地址连接、拒绝邀请和撤销配对。
- 用 Swift、C# 客户端验证设备查询、订阅、取消、重连、版本不兼容和授权过期。验证重复创建、并发关闭、缓冲区释放与 ABI 兼容性。
- 阻断 QUIC 后验证 TCP + TLS 连接、双向认证和能力协商。认证失败时拒绝访问。
- 检查客户端依赖及链接产物，验证常规构建无需 Protobuf 或 gRPC 工具链。
