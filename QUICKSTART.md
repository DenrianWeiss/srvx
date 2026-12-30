# srvx 快速开始

本版本在 macOS、Linux 和 Windows 上提供独立的 Go 守护进程、纯 C 客户端和可选的 C 命令行。多台设备通过显式邀请加入同一网络，自动同步成员列表。各设备通过已认证连接查询和访问应用服务。默认首选 QUIC，路径不可用时自动改用 TCP + TLS。

## macOS 和 Linux 构建

需要 Go 1.26 或以上、CMake 3.16 或以上及 C11 编译器。在 srvx 仓库根目录运行以下命令。Go 构建和 C 构建可以分别执行。

```sh
cmake -S . -B build
cmake --build build
go build -o build/srvxd ./cmd/srvxd
```

C 客户端提供 `include/srvx.h` 和 `client/srvxc.c` 源码、`build/libsrvxc.a` 静态库、`build/libsrvxc.dylib` 或 `build/libsrvxc.so` 动态库，以及可独立编译的 `build/srvxc-single.c`。应用可用 C11 和 POSIX 线程直接编译客户端。

```sh
cc -std=c11 -pthread -Iinclude app.c client/srvxc.c -o app
cc -std=c11 -pthread -c build/srvxc-single.c -o srvxc.o
```

应用通过 `srvx_client_open` 连接本机守护进程，提供由应用保存的稳定标识。注册服务时用稳定的 `instance` 和编号 `0` 请求自动分配。守护进程保留服务编号，应用重启后再次注册即可取得原编号。服务对已入网设备可查询，调用前需通过 `srvx_service_allow` 为设备 ID 或 `*` 授权。`srvx_channel_open` 和 `srvx_channel_accept` 建立独立数据通道，通过 `srvx_channel_read` 和 `srvx_channel_write` 收发最多 64 KiB 的二进制块。每个通道的读取和写入可同时进行，同一方向由调用方串行使用。销毁句柄前先停止使用它的线程。控制调用在同一客户端句柄上串行执行。

大块流式收发和共享内存接口见[大块传输](docs/streams.md)。

## Windows

可用 Visual Studio 2022 的 C++ 桌面开发工具和 CMake 3.21 以上版本。在 PowerShell 中执行以下命令。MinGW-w64 也可使用 CMake 构建。

```powershell
cmake -S . -B build-win -G "Visual Studio 17 2022" -A x64
cmake --build build-win --config Release
cmake --install build-win --config Release --prefix .\dist-win
go build -o .\dist-win\bin\srvxd.exe ./cmd/srvxd
.\dist-win\bin\srvxd.exe
```

在另一终端运行 `.\dist-win\bin\srvxctl.exe devices`。新建网络用 `init`，加入已有网络用 `join`。默认配置位于 `%APPDATA%\srvx\srvx.toml`，本机数据位于 `%LOCALAPPDATA%\srvx`。对于自定义数据目录，将守护进程打印的完整管道名传给 `--endpoint` 或赋给 `$env:SRVX_ENDPOINT`。例如手动指定端点时，两个终端使用相同的管道名。

```powershell
.\dist-win\bin\srvxd.exe --allow-multiple --data-dir "$env:LOCALAPPDATA\srvx-dev" --endpoint '\\.\pipe\srvx-dev'
# 另一终端
.\dist-win\bin\srvxctl.exe --endpoint '\\.\pipe\srvx-dev' devices
```

C 应用使用 UTF-8 字符串。默认实例可调用 `srvx_client_open(NULL, "my-app", &client)`。客户端只连接本机管道并核对服务端账户。使用 CMake 时链接 `srvxc_static` 或 `srvxc_shared` 即可。直接使用 MSVC 时有以下选择。

- 动态链接时定义 `SRVX_USE_DLL`，链接 `srvxc.lib`，随应用分发 `srvxc.dll`。
- 静态链接时用 `srvxc_static.lib`。源码集成可选 `client/srvxc.c` 和同目录的 `windows.inc`，或安装目录下的 `share/srvx/srvxc-single.c`。静态和源码集成都需链接 `advapi32.lib shell32.lib ole32.lib uuid.lib bcrypt.lib`。

端到端测试会在临时数据目录启动两个回环节点并占用默认管道，请先退出默认实例。测试覆盖默认管道、指定端点、邀请入网、中文参数、流和数据报回显。

```powershell
$env:SRVX_TEST_CTL = (Resolve-Path .\dist-win\bin\srvxctl.exe).Path
go test -count=1 -v ./cmd/srvxd
```

## 启动与旧数据升级

macOS 和 Linux 上直接运行 `build/srvxd` 会自动读取 `$XDG_CONFIG_HOME/srvx/srvx.toml`（默认 `~/.config/srvx/srvx.toml`），身份和数据库默认保存在 `~/.local/share/srvx/state.db`。详见[默认目录与升级](docs/configuration.md)。

每个用户默认只运行一个 `srvxd`。已经有实例时，直接启动第二个进程会报错退出。若确需多个工作空间，给额外实例加 `--allow-multiple`，并指定独立的 `--data-dir`。同时使用固定的 `--endpoint` 或 `--listen` 时，这两项也要分别指定。客户端用 `--endpoint` 或 `SRVX_ENDPOINT` 选择实例。

升级前停止旧守护进程。用原数据目录启动新版本，首次启动会把旧 `state.json` 中的设备身份、成员变更和服务编号导入 bbolt 数据库 `state.db`。原文件保留，此后不会跟随新数据库更新。两个文件都包含设备私钥，备份时请妥善保管。不要通过删除数据库来切换版本，否则可能恢复已经过期的成员资格。

## 三台设备组网

每台设备分别启动 srvxd，选择一个该设备的 TCP 和 UDP 都可使用的端口。示例中三台设备在各自的局域网地址上使用端口 41380。将 `192.168.1.10` 替换为当前设备的地址，其他设备使用各自的地址和设备名称。

```sh
build/srvxd --name office-a --data-dir ./state --endpoint ./srvx.sock \
  --listen 0.0.0.0:41380 --advertise 192.168.1.10:41380
```

在 A 上初始化网络，生成两份分别交给 B、C 的邀请。

```sh
export SRVX_ENDPOINT=./srvx.sock
build/srvxctl init
build/srvxctl invite
build/srvxctl invite
```

在 B 和 C 上各使用自己收到的完整邀请。邀请绑定发出者的设备身份，十分钟内单次使用。将邀请作为一个参数传给命令。

```sh
export SRVX_ENDPOINT=./srvx.sock
build/srvxctl join '<收到的邀请>'
build/srvxctl devices
```

`build/srvxctl discover` 可查看 DNS-SD 发现的候选地址。使用其他网卡地址时，把实际可达的 `host:port` 作为 `join` 的第二个参数。认证仍校验邀请中的身份。

A 启动一个允许所有网内成员访问的演示服务。

```sh
build/srvxctl echo echo demo 1
```

B 和 C 都可将 A 的设备 ID 填入以下命令。

```sh
build/srvxctl services '<A 的设备 ID>'
SRVX_TRACE=1 build/srvxctl send '<A 的设备 ID>' echo 1 stream 'hello'
build/srvxctl send '<A 的设备 ID>' echo 1 datagram 'one' 'two'
```

设置 `SRVX_TRACE=1` 后，`send` 会在标准错误中输出实际使用的 `transport=quic` 或 `transport=tcp`。C 应用可调用 `srvx_channel_transport`。QUIC 数据报可能丢失或乱序，TCP 回退时保持消息边界并可靠、有序交付。只需 TCP 时，可在启动时传 `--no-quic` 或在 TOML 中设置 `no_quic = true`。

结束 A 的演示服务后，可用 `build/srvxctl release echo demo` 永久释放编号。

## 验证

```sh
go test ./...
tests/lan-smoke.sh
# 仅在当前用户没有运行 srvxd 时执行
tests/instance-smoke.sh
# 可选，传入仍使用 state.json 的旧版可执行文件
tests/upgrade-smoke.sh /path/to/old/srvxd
```

Go 测试包含消息编解码、成员历史收敛、服务编号和 C ABI 互操作，以及基于已连接套接字的多进程 TLS 和并发数据通道测试。`lan-smoke.sh` 启动三个真实监听进程，需要允许本机创建 Unix 套接字和绑定 TCP、UDP 回环地址。它分别验证 QUIC 流和数据报，以及向只开启 TCP 的对端自动回退。`instance-smoke.sh` 验证重复启动、独立实例和异常退出后的重启。
