package config

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// envFileName 是默认读取的配置文件，与 docker compose 使用的是同一个文件。
const envFileName = ".env"

// loadEnvFile 依次在「当前目录」与「可执行文件所在目录」查找 .env，
// 把其中的键值写入进程环境变量；已经存在的环境变量优先，不会被覆盖。
// 返回实际加载的文件路径（没找到时为空串），便于启动日志提示密钥来源。
func loadEnvFile() string {
	dirs := []string{"."}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	for _, dir := range dirs {
		path := filepath.Join(dir, envFileName)
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		err = parseEnvFile(f)
		f.Close()
		if err != nil {
			// 解析失败不阻止启动：环境变量仍然可用，由启动日志暴露问题。
			return path
		}
		return path
	}
	return ""
}

// parseEnvFile 解析 .env 内容：忽略空行与 # 注释，支持 export 前缀与单双引号，
// 无法识别的行会被跳过，而不是让整个进程启动失败。
func parseEnvFile(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		key, value, ok := parseEnvLine(scanner.Text())
		if !ok {
			continue
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// parseEnvLine 把一行 KEY=VALUE 拆成键值；注释、空行、缺少键名或 = 的行返回 ok=false。
func parseEnvLine(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	line = strings.TrimPrefix(line, "export ")
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:eq])
	if !validEnvKey(key) {
		return "", "", false
	}
	value = strings.TrimSpace(line[eq+1:])
	if len(value) >= 2 {
		quote := value[0]
		if (quote == '"' || quote == '\'') && value[len(value)-1] == quote {
			value = value[1 : len(value)-1]
		}
	}
	return key, value, true
}

// validEnvKey 只接受 POSIX 环境变量名，避免把奇怪的行写进进程环境。
func validEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		switch {
		case r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
