<!-- i18n-source: docs/herdr-install.md sha256:53623271ee3c -->
[English](../herdr-install.md) | **简体中文**

# 一键安装 `herdr`

Corral 支持通过 SSH/SFTP 从网关直接向目标主机一键安装 [herdr](https://github.com/herdrdev/herdr)（Apache-2.0）。目标主机**无需**联网，也**无需** `root` 权限。

## 来源、版本与完整性校验

Corral 容器镜像在构建阶段通过 `scripts/fetch-herdr.sh` 内置来自 [herdr GitHub Releases](https://github.com/herdrdev/herdr/releases/tag/v0.9.5) 的官方预编译二进制：

- **固定版本**：`0.9.5`（Corral 要求 `herdr >= 0.9.5`）
- **许可证**：Apache-2.0（已收录于 `web/public/THIRD-PARTY-NOTICES.txt`）
- **支持的平台与硬编码 SHA-256 摘要**：

| 平台 | 官方产物地址 | 硬编码 SHA-256 |
|---|---|---|
| Linux `amd64`（`x86_64`） | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-linux-x86_64` | `14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d` |
| Linux `arm64`（`aarch64`） | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-linux-aarch64` | `17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c` |
| macOS `amd64`（`x86_64`） | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-macos-x86_64` | `5fb0a908ec7f6745e3e245738b06bfad56c46391c391ab3c0955fbead01f1369` |
| macOS `arm64`（`aarch64`） | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-macos-aarch64` | `fb77c2232a05a8035421382c894392f4174e4e38a18e48af3dd0290157c3a7e2` |

构建时会对每次下载校验其硬编码 SHA-256 摘要，任何不匹配都会立即中止构建。

在本地（非 Docker）运行网关时，可执行 `make herdr` 将二进制下载并校验至 `dist/herdr`，随后设置 `CORRAL_HERDR_DIR=./dist/herdr`（或将 `herdr/` 目录放在 `corral` 可执行文件同级目录下）。

## 安装位置与执行流程

主机所有者在 Corral 中发起安装时，网关会按以下流程执行：

1. **安装前检查**：通过该主机已认证的 SSH 连接（认证方式为*每次输入密码*的主机会提示输入一次性密码，且绝不保存或记入日志），探测 `uname -s`、`uname -m`、`$HOME` 以及 `~/.local/bin/herdr` 是否已存在。
2. **防误覆盖保护**：若 `~/.local/bin/herdr` 已存在且**并非**由 Corral 安装（通过 `~/.local/state/corral/herdr-install.json` 及 SHA-256 比对确认），Corral 会中止安装并保持原有文件不动，除非用户明确选择**替换并安装**。
3. **原子上传与校验**：
   - 通过 SFTP 将对应平台的二进制上传至唯一临时文件 `~/.local/bin/.herdr.tmp.<nonce>`，权限设为 `0755`。
   - 通过 SFTP 回读已上传文件，校验其 SHA-256 摘要与网关侧二进制一致。
   - 落盘前执行 `<tmp> --version`，验证其可运行且版本满足 `>= 0.9.5`。
   - 通过原子重命名（`mv -f`）将临时文件移至 `~/.local/bin/herdr`，并执行 `~/.local/bin/herdr --version` 校验最终二进制。
   - 将安装归属元数据写入 `~/.local/state/corral/herdr-install.json`（权限 `0600`）。
   - 任何步骤出错都会清理临时文件，不会遗留残缺二进制。
4. **能力刷新**：立即重新探测主机能力，更新主机的可用功能级别，并在主机打开选择器中显示 `herdr`。

### 写入目标主机的文件

- `~/.local/bin/herdr`——`herdr` 可执行文件（`0755`）
- `~/.local/state/corral/herdr-install.json`——Corral 安装元数据（`0600`）

Corral 在探测和启动 `herdr` 会话时会自动将 `~/.local/bin` 加入 `PATH`，无需手动修改 shell 启动脚本即可正常使用。

### 不支持的平台与手动安装

若目标主机的操作系统或 CPU 架构没有内置二进制（或无法识别），Corral 会提示不支持一键安装，并提供手动安装命令：

```sh
curl -fsSL https://herdr.dev/install.sh | sh
```

Corral 不会自动安装 `tmux`；缺少 `tmux` 时，界面会展示适配该主机操作系统/发行版的可复制包管理器命令（例如 `sudo apt install tmux`、`sudo dnf install tmux`、`sudo pacman -S tmux`、`sudo apk add tmux`、`sudo zypper install tmux` 或 `brew install tmux`）。

## 卸载方法

如需从目标主机移除由 Corral 安装的 `herdr`，请先停止不再需要的 `herdr` 会话，然后删除以下两个文件：

```sh
rm -f ~/.local/bin/herdr ~/.local/state/corral/herdr-install.json
```

如需一并清理 `herdr` 自身的运行时数据或配置，请检查 `~/.config/herdr` 与 `~/.local/share/herdr`（或 `$XDG_CONFIG_HOME/herdr` / `$XDG_DATA_HOME/herdr`）。
