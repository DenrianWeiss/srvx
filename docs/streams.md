# 大块传输

使用可靠流发送文件或内存块。应用先约定总字节数，接收方应按业务上限校验长度。新客户端和新守护进程在 macOS、Linux、Windows 上可协商 1 MiB 本机发送帧，旧守护进程自动回退到 64 KiB。对端无需升级。数据报和原 C 单帧接口仍限制为 64 KiB。

| 数据来源 | 发送 | 接收 |
| --- | --- | --- |
| Go 缓冲区或已映射的内存切片 | `stream.Write(buf)` | `io.ReadFull(stream, buf)` |
| Go 文件或其他流 | `stream.SendN(src, size)` | `stream.ReceiveN(dst, size)` |
| C 调用方缓冲区 | `srvx_stream_write_all(ch, buf, size)` | `srvx_stream_read_exact(ch, buf, size)` |
| 已有缓冲区写入共享区 | Go 的 `stream.WriteShared(buf)` 或 C 的 `srvx_stream_write_shared(ch, buf, size)` | 使用任一普通流接收接口 |
| 数据源直接填充共享区 | Go 的 `stream.SendSharedN(src, size)` 或 C 的 `srvx_stream_send_from(ch, size, fill, ctx)` | 使用任一普通流接收接口 |
| Linux Go 已封存 memfd | `stream.SendShared(file)` | 使用任一普通流接收接口 |

以上接口不附加对象长度，零长度读写不发送帧。每个方向由应用串行操作，可同时收发。发生传输错误时关闭流，避免重复发送已交付的前缀。发送成功只表示已提交给本机，若需要确认远端落盘，由应用返回确认。C 接收直接写入调用方缓冲区，若在帧中间停止，继续使用 `srvx_stream_read_exact` 读完后才能切换回 `srvx_channel_read`。

Go 的 `Write` 在 Unix 套接字上以向量写提交帧头和载荷，Windows 命名管道按顺序写入两段。调用返回前保持缓冲区有效且不修改。

macOS、Linux 和 Windows 的共享发送接口优先使用每条可靠流独立的 1 MiB 环形缓冲区。调用 `stream.SupportsRing()` 或 `srvx_stream_supports_ring(ch)` 查询。客户端每次最多提交 128 KiB，空间不足时可以交错使用普通帧。旧版 macOS 和 Windows 守护进程仍可通过 `WriteShared` 和 `srvx_stream_write_shared` 使用单块共享区。普通 `Write`、`SendN` 和 `srvx_stream_write_all` 保留原路径。

文件读取或现场生成数据时优先用 `SendSharedN` 或 `srvx_stream_send_from`，可直接填充共享区，省去客户端中间缓冲区拷贝。Go 的 `Read` 和 C 的填充回调均不得保留借用的缓冲区。C 回调必须填满指定长度并返回 0，失败返回非零。共享区可写，守护进程仍保留一次私有拷贝。Linux 已有不可变 memfd 可继续使用 `SendShared`。参见[基准结果和选择建议](../stream-performance.md)及[协议说明](../rpc.md#本机大帧与共享内存)。

## 共享接收与合并唤醒

Go 和 C 客户端在 macOS、Linux、Windows 上自动协商独立的接收环。双向都启用时，每条可靠流映射两个 1 MiB 数据区，各另有 64 字节元数据。首帧立即通知，应用尚未领取的后续帧可共用一次唤醒。环满、映射不可用或守护进程较旧时仍能接收普通帧。数据报沿用原格式。

| 需求 | Go | C |
|---|---|---|
| 查询接收环是否启用 | `stream.SupportsReceiveRing()` | `srvx_stream_supports_receive_ring(ch)` |
| 直接消费指定字节数 | `n, err := stream.ReceiveN(dst, size)` | `srvx_stream_receive_to(ch, size, consume, ctx)` |
| 需要保留数据副本 | `io.ReadFull(stream, buf)` | `srvx_stream_read_exact(ch, buf, size)` |

接收共享帧时，`ReceiveN` 将借用的切片直接传给 `dst.Write`。C 的 `consume(ctx, src, n)` 返回 0 表示消费成功。借用的内存只在本次调用期间有效，不能修改或保存，也不能在回调中重入同一流的读取。每次拿到的长度可以小于一帧，且可能跨多次回调完成一次接收请求。异步处理需要自行复制。调用方应检查长度和错误，失败后关闭通道。参见[接收基准](../stream-performance.md#接收方向)。
