# BirdNet 的项目镜像：在基础 agent 镜像上加 Android 构建工具链（编排器
# docs/install/agent-image.md「项目自带镜像」形状）。pipeline.yaml 顶层写
#   agent_dockerfile: agent.Dockerfile
# worker 会在首个任务启动前自动构建派生镜像：agent、review、verify 检查
# 容器都跑在它里面。构建上下文只有本文件、不带任何凭据；构建失败 = 配置
# 错误即停（不烧模型轮次），错误带构建日志尾部。改本文件后派生镜像按内容
# hash 自动重建。
#
# 为什么需要它（从 refs/mygo v0.10.0 源码逐条核实）：
#   - Windows exe 是纯 Go 交叉编译（-H=windowsgui + 纯 Go 生成的 .syso，
#     CGO_ENABLED=0 已实测过），基础镜像就能编——本文件不装任何 Windows
#     侧工具；
#   - Android APK 是另一回事（cmd/mygo/android.go）：Go 侧 CGO_ENABLED=1
#     走 NDK clang（aarch64-linux-android26-clang，buildmode=c-shared），
#     Kotlin 宿主工程由 Gradle 打包（内嵌工程 AGP 8.12.0 / Gradle 8.14.3，
#     compileSdk 36 → 需要 platforms;android-36），AGP 8.x 要求 JDK 17。
#     三个都只能进镜像层——「先镜像后 yaml」（openfl-farm #7 的 exit 127
#     教训：suite 用的工具镜像里没有，红了才知道）。
#
# 版本钉法：NDK 钉 27.1.12297006（r27b——mygo 自己 android.go 的版本排序
# 注释引用的就是它，是 mygo 0.10.0 实测过的 NDK 世代；本仓 minSdk 26、
# 16K 页对齐走 LDFLAGS -Wl,-z,max-page-size=16384，任何 r27 都支持）。
# sdkmanager 报某组件不存在时，错误会点名组件与可用版本，照错误改本行重跑
# 任务即可（镜像构建失败不烧模型钱）。
ARG AGENT_IMAGE
FROM ${AGENT_IMAGE}
USER root

# 基础镜像的 apt 源是 build-agent 时 APT_MIRROR 烙进去的 aliyun（VPS 实测
# ~190KB/s）——切回官方源（所有者指示；还原 = 烙入变换的逆：host 换回
# deb.debian.org、路径不动）。apt 只装 unzip（SDK zip 解包用，2026-12-20
# 首跑实证基础镜像不带它）。
RUN sed -i 's#https://mirrors.aliyun.com#https://deb.debian.org#g' /etc/apt/sources.list.d/debian.sources \
    && apt-get update && apt-get install -y --no-install-recommends unzip \
    && rm -rf /var/lib/apt/lists/*

# JDK 17（Temurin tarball）：mygo 内嵌 Gradle 工程的 AGP 8 把 Java 编译的
# toolchain 钉在 languageVersion=17——**精确匹配**，「17+」不成立（2026-12-20
# 首跑实证：JDK 21 能起 Gradle daemon、编译死于 "Cannot find a Java
# installation ... matching: {languageVersion=17}"）。Debian trixie 的 apt 已
# 无 openjdk-17（包面只剩 21/25），故从 Adoptium 拉 17 tarball 落进 /usr/lib/jvm
# （Gradle toolchain 自动探测的标准路径），JAVA_HOME 指它——daemon 运行、
# toolchain 编译、mygo doctor（「17 or later」）三者同一套 17。
RUN curl -fsSL -o /tmp/jdk17.tar.gz \
      "https://api.adoptium.net/v3/binary/latest/17/ga/linux/x64/jdk/hotspot/normal/eclipse" \
    && mkdir -p /usr/lib/jvm \
    && tar -xzf /tmp/jdk17.tar.gz -C /usr/lib/jvm/ \
    && mv /usr/lib/jvm/jdk-17.* /usr/lib/jvm/java-17-temurin \
    && rm /tmp/jdk17.tar.gz
ENV JAVA_HOME=/usr/lib/jvm/java-17-temurin

# Android SDK + NDK。mygo 的要求（findAndroidSDK 要求 ANDROID_HOME 下存在
# platforms/ 子目录；findAndroidNDK 取 ndk/ 下最新一版）：
#   platforms;android-36 —— compileSdk 36 的 android.jar
#   build-tools;36.0.0 —— AGP 打包用的配套工具
#   ndk;27.1.12297006  —— cgo 交叉编译的 clang 工具链
ENV ANDROID_HOME=/opt/android-sdk
RUN mkdir -p ${ANDROID_HOME}/cmdline-tools \
    && curl -fsSL https://dl.google.com/android/repository/commandlinetools-linux-11076708_latest.zip -o /tmp/tools.zip \
    && unzip -q /tmp/tools.zip -d ${ANDROID_HOME}/cmdline-tools \
    && mv ${ANDROID_HOME}/cmdline-tools/cmdline-tools ${ANDROID_HOME}/cmdline-tools/latest \
    && rm /tmp/tools.zip \
    && yes | ${ANDROID_HOME}/cmdline-tools/latest/bin/sdkmanager --licenses >/dev/null \
    && ${ANDROID_HOME}/cmdline-tools/latest/bin/sdkmanager \
         "platforms;android-36" "build-tools;36.0.0" "ndk;27.1.12297006" \
         >/dev/null

# AGP 8.13 的 AGP-to-BuildTools 映射默认要求 build-tools;35.0.0（首跑实证：
# minifyReleaseWithR8 解析时 sdkmanager 自动装 35——镜像里预装的 36 不满足
# 它的映射），运行期它可能还要往 SDK 目录装别的增量组件：SDK 目录必须对
# agent 可写（chmod a+w；首跑实证「The SDK directory is not writable」死于此）。
# 切回 agent 用户前 chown + chmod 一并做掉。
RUN chmod -R a+w ${ANDROID_HOME}

# Gradle 本体不装：mygo 生成 gradlew（wrapper 8.14.3），首跑从
# services.gradle.org 下载发行版、从 maven.google.com / maven central 拉
# AGP 依赖——落在 GRADLE_USER_HOME（pipeline.yaml 的 cache 段把它指进
# 编排器缓存卷，跨任务复用）。Gradle 的其余写入落工程目录与 GRADLE_USER_HOME。
USER agent
