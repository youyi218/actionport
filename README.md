# ActionPort

在 Mac 上浏览、挑选、导入和导出 DJI 相机存储卡里的素材。

插上存储卡就能看到按拍摄日期排好的视频和照片，分段录制的视频会自动合成一条。看完把废片删掉，把要的素材一键导入电脑并逐个核对，最后清空存储卡放回相机。

## 功能

- **浏览**：视频和照片按拍摄日期分组，缩略图保持原比例。被相机拆成多段的长视频合成一条，连续播放。
- **播放**：优先用低码率预览文件（LRF）快速预览，也可以切换到原片。支持全屏、逐帧、键盘快捷键。
- **照片**：大图查看，可以缩放，并显示拍摄参数（EXIF）。
- **删除**：移到废纸篓，同一条素材的所有文件（分段、LRF、SRT、DNG）一起删除，⌘Z 可以撤销。
- **导出**：导出为 MP4 1080p 或 720p（H.264 或 HEVC，使用 Mac 的硬件编码，速度快），或者把分段无损合并成一个文件。可以先剪掉首尾，也可以保留 120 fps。
- **一键导入**：把卡上的全部素材按拍摄日期复制到电脑（默认 `影片/DJI 素材`），每个文件写完都会重新读一遍并核对。已经导入的会跳过，中断后可以接着导入，在电脑上删掉的素材不会再被导回来。
- **清空存储卡**：确认素材都已导入并核对过以后，可以直接格式化存储卡，然后推出。有没导入的素材时会明确提醒。

## 系统要求

- Apple 芯片（M1 及更新）的 Mac
- macOS 12 或更新版本

ffmpeg 已经内置在 App 里，不需要另外安装。

## 安装

1. 在 [Releases](../../releases) 页面下载最新的 `actionport-x.y.z-arm64.dmg`。
2. 打开 dmg，把 **ActionPort** 拖进「应用程序」文件夹。
3. 第一次打开时，macOS 会提示无法验证开发者，因为这个 App 没有经过 Apple 公证。处理方法：
   - 打开「系统设置 → 隐私与安全性」，在页面下方找到 ActionPort，点「仍要打开」。
   - 如果提示「已损坏，无法打开」，在终端运行下面这行命令，再打开 App：

     ```sh
     xattr -dr com.apple.quarantine "/Applications/ActionPort.app"
     ```

## 推荐工作流程

1. 插上存储卡，打开 ActionPort。
2. 浏览素材，把明显的废片删掉。
3. 点「导入到电脑…」（⌘I），等导入完成并显示「可以放心清卡」。
4. 在 `影片/DJI 素材` 里抽查几条视频，重要的素材再备份一份到移动硬盘。
5. 点「清空存储卡…」，完成后推出存储卡，放回相机。

## 从源码构建

需要 [Go](https://go.dev)、[Bun](https://bun.sh) 和 Xcode 命令行工具。

```sh
bun install
scripts/build-ffmpeg.sh   # 从 FFmpeg 官方源码编译内置的 ffmpeg 和 ffprobe
bun run dev               # 开发模式运行
bun run build             # 生成 App 和 dmg，输出在 build.noindex/
```

不运行 `build-ffmpeg.sh` 也可以开发，App 会使用 Homebrew 安装的 ffmpeg（`brew install ffmpeg`）。

测试：

```sh
go test ./...
DJI_DISK_TEST=1 go test ./internal/disk   # 会创建并格式化一个临时磁盘映像
DJI_FFMPEG_DIR=$PWD/resources/darwin-arm64/bin go test ./internal/export   # 用内置的 ffmpeg 测试导出
```

测试里生成示例视频需要 Homebrew 的 ffmpeg（带 libx264）。

## 许可证

ActionPort 以 [GPL-3.0](LICENSE) 授权。

## 第三方软件

App 内置的 ffmpeg 和 ffprobe 来自 [FFmpeg](https://ffmpeg.org)，以 LGPL 2.1 或更新版本授权。它们是用 `scripts/build-ffmpeg.sh` 从官方源码编译的，没有启用 GPL 或非自由组件。许可证文本在 App 的 `Contents/Resources/licenses/ffmpeg` 里，对应版本的源码和每个版本的安装包一起放在 Releases 页面。

ActionPort 1.0.0 发布时叫 DJI Preview，为了避免和 DJI 的商标混淆改了名字。

DJI 是 SZ DJI Technology Co., Ltd. 的商标。本项目与 DJI 没有任何关联，也没有得到 DJI 的认可。
