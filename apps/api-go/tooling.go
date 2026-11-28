package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	projectRootOnce sync.Once
	projectRootDir  string

	loginPattern     = regexp.MustCompile(`(?i)sign in to confirm|not a bot|login required|login to|cookies.*auth|登录|需要登录`)
	rateLimitPattern = regexp.MustCompile(`(?i)HTTP Error (412|429)|Too Many Requests|risk control`)
)

// projectRoot finds the monorepo root so tool binaries resolve the same way from any cwd.
func projectRoot() string {
	projectRootOnce.Do(func() {
		starts := make([]string, 0, 2)
		if cwd, err := os.Getwd(); err == nil {
			starts = append(starts, cwd)
		}
		if executable, err := os.Executable(); err == nil {
			starts = append(starts, filepath.Dir(executable))
		}
		for _, start := range starts {
			dir := start
			for {
				if _, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil {
					projectRootDir = dir
					return
				}
				parent := filepath.Dir(dir)
				if parent == dir {
					break
				}
				dir = parent
			}
		}
		if len(starts) > 0 {
			projectRootDir = starts[0]
		}
	})
	return projectRootDir
}

func ytDlpPath() string {
	if value := strings.TrimSpace(os.Getenv("YTDLP_PATH")); value != "" {
		return value
	}
	name := "yt-dlp"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(projectRoot(), ".tools", name)
}

func ffmpegPath() string {
	if value := strings.TrimSpace(os.Getenv("FFMPEG_PATH")); value != "" {
		return value
	}
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bundled := filepath.Join(projectRoot(), "node_modules", "ffmpeg-static", name)
	if _, err := os.Stat(bundled); err == nil {
		return bundled
	}
	return "ffmpeg"
}

// configureMediaTools mirrors the Node entry point: reuse ffmpeg-static when configured.
func configureMediaTools() {
	if strings.TrimSpace(os.Getenv("FFMPEG_PATH")) != "" {
		return
	}
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bundled := filepath.Join(projectRoot(), "node_modules", "ffmpeg-static", name)
	if _, err := os.Stat(bundled); err == nil {
		os.Setenv("FFMPEG_PATH", bundled)
	}
}

func envSeconds(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	number, err := strconv.Atoi(value)
	if err != nil || number <= 0 {
		return fallback
	}
	return number
}

func appendBilibiliCookie(args []string) []string {
	if strings.TrimSpace(os.Getenv("YTDLP_COOKIES_FILE")) != "" {
		return args
	}
	if cookie := bilibiliCookie(); cookie != "" {
		return append(args, "--add-header", "Cookie: "+cookie)
	}
	return args
}

func isBilibiliArgs(args []string) bool {
	for _, argument := range args {
		lower := strings.ToLower(argument)
		if strings.Contains(lower, "bilibili.com") || strings.Contains(lower, "b23.tv") {
			return true
		}
	}
	return false
}

func bilibiliCookie() string {
	if token := strings.TrimSpace(os.Getenv("BILIBILI_SESSION_TOKEN")); token != "" {
		return "SESSDATA=" + token
	}
	return strings.TrimSpace(os.Getenv("BILIBILI_COOKIE"))
}

func runYtDlp(args []string, directory string) (string, error) {
	common := []string{
		"--ignore-config", "--no-playlist", "--no-warnings", "--no-progress",
		"--socket-timeout", "30", "--retries", "2", "--extractor-retries", "2",
	}
	if node, err := exec.LookPath("node"); err == nil {
		common = append(common, "--js-runtimes", "node:"+node)
	}
	if cookies := strings.TrimSpace(os.Getenv("YTDLP_COOKIES_FILE")); cookies != "" {
		common = append(common, "--cookies", cookies)
	} else if isBilibiliArgs(args) {
		if cookie := bilibiliCookie(); cookie != "" {
			common = append(common, "--add-header", "Cookie: "+cookie)
		}
	}
	if proxy := strings.TrimSpace(os.Getenv("YTDLP_PROXY")); proxy != "" {
		common = append(common, "--proxy", proxy)
	}
	if ffmpeg := strings.TrimSpace(os.Getenv("FFMPEG_PATH")); ffmpeg != "" {
		common = append(common, "--ffmpeg-location", ffmpeg)
	}

	timeout := time.Duration(envSeconds("MEDIA_TIMEOUT_SECONDS", 600)) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	command := exec.CommandContext(ctx, ytDlpPath(), append(common, args...)...)
	command.Dir = directory
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	if err := command.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return "", errors.New("未找到 yt-dlp，请在项目目录运行 pnpm setup:media")
		}
		diagnostic := stderr.String()
		if os.Getenv("YTDLP_DEBUG") == "1" {
			preview := strings.TrimSpace(diagnostic)
			if len(preview) > 4000 {
				preview = preview[:4000] + "…"
			}
			fmt.Fprintf(os.Stderr, "[yt-dlp] %s\n", preview)
		}
		if loginPattern.MatchString(diagnostic) {
			return "", errors.New("平台要求登录或验证当前访问，请在 .env 的 YTDLP_COOKIES_FILE 配置你导出的 Cookie 文件后重试")
		}
		if rateLimitPattern.MatchString(diagnostic) {
			return "", errors.New("平台暂时限流或触发风控，请稍后重试并检查访问网络")
		}
		// Never expose subprocess arguments/stderr: they may contain cookies or signed URLs.
		return "", errors.New("视频平台读取失败：请检查网络、视频访问权限，以及 .env 中的代理或 Cookie 配置")
	}
	return stdout.String(), nil
}

func commandAvailable(path string, versionArgument string) bool {
	if strings.ContainsAny(path, `/\`) {
		_, err := os.Stat(path)
		return err == nil
	}
	if _, err := exec.LookPath(path); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, path, versionArgument).Run() == nil
}

func mediaCapabilities() MediaCapabilities {
	return MediaCapabilities{
		YtDlpAvailable:  commandAvailable(ytDlpPath(), "--version"),
		FfmpegAvailable: commandAvailable(ffmpegPath(), "-version"),
		AsrConfigured:   strings.TrimSpace(os.Getenv("ASR_API_KEY")) != "",
	}
}
