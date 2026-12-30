# 默认目录与升级

[配置示例](../srvx.example.toml)使用顶层 TOML 单行字符串和布尔值。命令行参数优先于配置文件。

macOS 和 Linux 使用相同的 [XDG 目录规则](https://specifications.freedesktop.org/basedir/latest/)。相对路径形式的 XDG 环境变量会被忽略。

| 用途 | 默认路径 | 变量未设置时 |
| --- | --- | --- |
| 用户配置 | `$XDG_CONFIG_HOME/srvx/srvx.toml` | `~/.config/srvx/srvx.toml` |
| 身份、成员和服务绑定 | `$XDG_DATA_HOME/srvx/state.db` | `~/.local/share/srvx/state.db` |
| 本机通信 | `$XDG_RUNTIME_DIR/srvx.sock` | 数据目录中的 `srvx.sock` |

可把 [示例](../srvx.example.toml) 复制到用户配置路径。找不到用户配置时，按 `XDG_CONFIG_DIRS` 中的顺序查找各目录下的 `srvx/srvx.toml`，默认查找 `/etc/xdg/srvx/srvx.toml`。只读取首个找到的文件，都不存在时使用内置默认值。指定 `--config` 时只读指定文件。配置无效或指定文件不存在时启动失败。

升级前先停止旧实例。默认数据目录中没有 `state.db` 或 `state.json` 时，自动从旧默认目录复制数据库，旧版 JSON 也可导入。macOS 旧目录为 `~/Library/Application Support/srvx`，Linux 为原用户配置目录下的 `srvx`。旧文件含私钥，保留作备份且不会继续更新。显式设置 `--data-dir` 或 `data_dir` 时只使用指定目录，默认套接字也随之放入该目录。自定义套接字时请给 `srvxctl` 指定 `--endpoint` 或 `SRVX_ENDPOINT`。

## Windows 服务端

`srvxd.exe` 通过 Windows Known Folders 解析当前账户的实际目录，支持系统文件夹重定向。下表使用常见环境变量表示对应位置。

| 用途 | Windows 路径 |
| --- | --- |
| 用户配置 | `%APPDATA%\srvx\srvx.toml` |
| 无用户配置时读取的系统配置 | `%ProgramData%\srvx\srvx.toml` |
| 设备身份、成员和服务绑定 | `%LOCALAPPDATA%\srvx\state.db` |
| 同一用户的实例锁 | `%LOCALAPPDATA%\srvx\run\` |

配置可以漫游，设备私钥默认保留在本机。可用 `--config`、`--data-dir` 覆盖路径。TOML 中的 Windows 路径建议使用单引号，如 `data_dir = 'D:\private\srvx'`。数据目录及数据库的访问权限应仅授予当前账户、SYSTEM 和本机管理员组。

本机 IPC 使用仅限当前用户的命名管道，默认名称由用户 SID 和工作空间路径决定，启动后打印完整管道名。Windows 版 `srvxc` 和 `srvxctl` 使用同一套命名规则。C 应用通过 `srvx_client_open(NULL, "my-app", &client)` 连接默认实例。指定工作空间时传入启动时打印的 UTF-8 管道名。`srvxctl` 依次采用 `--endpoint`、`SRVX_ENDPOINT`、默认管道。详见 [Windows 构建与测试](../QUICKSTART.md#windows)。

## 同一用户运行多个实例

默认每个系统用户只能启动一个 `srvxd`。已有实例运行时再次启动会打印错误并以非零状态退出。进程退出后系统自动释放锁。额外的实例需显式指定 `--allow-multiple`，并各自使用独立的数据目录、IPC 端点与网络监听地址。该开关不允许两个进程共享同一数据库。

```sh
build/srvxd --allow-multiple --data-dir ./workspace2 --listen 127.0.0.1:0
# 另开终端查看此实例
build/srvxctl --endpoint ./workspace2/srvx.sock devices
```
