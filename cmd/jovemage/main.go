package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jiujiu532/jovemage/internal/app"
	"github.com/jiujiu532/jovemage/internal/version"
)

func main() {
	opts, err := parseOptions(os.Args[1:])
	if err != nil {
		// flag.ContinueOnError 已向 stderr 打印错误与用法；保持标准 flag 包的
		// ExitOnError 退出码 2，避免非法参数被静默忽略后以默认值启动。
		os.Exit(2)
	}
	if err := app.Run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "jovemage: %v\n", err)
		os.Exit(1)
	}
}

// parseOptions 解析命令行参数为 app.Options。独立成函数便于入口测试覆盖默认值
// 与显式候选旗标（如 -task-checkpoint-path）的接线。生产默认不注入 ImageTasks、
// ProbeRefresher、Search 或真实 provider，也不把 loopback 加入 bridge allowlist。
func parseOptions(args []string) (app.Options, error) {
	fs := flag.NewFlagSet("jovemage", flag.ContinueOnError)
	configPath := fs.String("config", "", "config.json 路径；默认读取 CHATGPT2API_CONFIG 或仓库根 config.json")
	dataDir := fs.String("data-dir", "data", "运行数据目录；默认 data")
	ownerDir := fs.String("owner-dir", "", "Go owner 状态目录；为空时使用 <data-dir>/go_migrate/owners")
	stopProofDir := fs.String("stop-proof-dir", "", "跨进程停止证明 marker 目录；为空时使用 <data-dir>/go_migrate/python_stopped")
	leaseTTLSeconds := fs.Int64("lease-ttl-seconds", 0, "Go owner 写权租约有效时长（秒）；0 时回退配置/默认 5 分钟")
	taskCheckpointPath := fs.String("task-checkpoint-path", "", "Track B 任务 checkpoint 持久化路径；空则不启用持久化，不从 data-dir 猜测")
	listen := fs.String("listen", "", "监听地址，默认 127.0.0.1:8000")
	webRoot := fs.String("web-root", defaultWebRoot(), "静态资源目录；空则不挂载")
	versionPath := fs.String("version-file", "VERSION", "VERSION 文件路径；相对裸文件名按可执行文件目录解析")
	if err := fs.Parse(args); err != nil {
		return app.Options{}, err
	}

	return app.Options{
		ConfigPath:         *configPath,
		DataDir:            *dataDir,
		OwnerDir:           *ownerDir,
		StopProofDir:       *stopProofDir,
		LeaseTTL:           time.Duration(*leaseTTLSeconds) * time.Second,
		TaskCheckpointPath: *taskCheckpointPath,
		VersionPath:        version.Resolve(*versionPath),
		Listen:             *listen,
		WebRoot:            *webRoot,
	}, nil
}

func defaultWebRoot() string {
	for _, candidate := range []string{"web_dist", "web-vue/dist"} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}
