# srvx

srvx 让局域网中的应用通过设备 ID 和服务编号互相连接。每台设备运行一个 `srvxd`，本机应用通过 [Go 客户端](srvxc/) 或 [C 接口](include/srvx.h) 注册服务、授权访问和收发数据。

- 支持 macOS、Linux 和 Windows，可通过一次性邀请或交互式配对组网。
- 设备相互验证身份，优先使用 QUIC，路径不可用时回退到 TCP + TLS。
- 提供可靠双向流和数据报。大块流传输可在应用与本机守护进程之间使用共享内存环形缓冲区。

## 快速开始

macOS 和 Linux 需要 Go 1.26+、CMake 3.16+ 和 C11 编译器。在两台设备上分别执行以下命令，保持守护进程运行。Windows 请参阅 [Windows 构建说明](QUICKSTART.md#windows)。

```sh
cmake -S . -B build
cmake --build build
go build -o build/srvxd ./cmd/srvxd
./build/srvxd
```

在设备 A 另开终端，创建网络并生成一次性邀请。

```sh
./build/srvxctl init
./build/srvxctl invite
```

将邀请私下发给设备 B 的使用者。在 B 的另一终端执行以下命令，替换引号内的内容。两台设备都出现在列表中即表示入网成功。

```sh
./build/srvxctl join '<完整邀请>'
./build/srvxctl devices
```

入网后，应用仍需单独授权服务访问。可按[回显示例](QUICKSTART.md#三台设备组网)验证流和数据报。

## 文档

- [构建、部署与测试](QUICKSTART.md) · [配置示例](srvx.example.toml) · [目录与升级](docs/configuration.md)
- [大块传输与共享内存](docs/streams.md) · [性能测试](stream-performance.md)
- [本机协议与服务注册](rpc.md) · [成员管理](membership.md) · [设计目标](docs/design.md)
