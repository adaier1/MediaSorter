// Package store 提供统一的存储后端抽象：本地目录、WebDAV、SMB。
package store

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"
)

// Entry 一个文件/目录条目。
type Entry struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"` // 后端内相对路径（正斜杠）
	IsDir     bool      `json:"is_dir"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"mod_time"`
	StorageID string    `json:"storage_id"`
	ETag      string    `json:"etag,omitempty"` // 远程存储 ETag（可选）；本地/SMB 为空
}

// Backend 存储后端接口。所有路径均使用正斜杠的相对路径。
type Backend interface {
	// ID 返回存储配置 ID。
	ID() string
	// Name 返回显示名。
	Name() string
	// Type 返回类型。
	Type() string
	// Ping 检查连通性。
	Ping(ctx context.Context) error
	// List 列出目录下的条目（非递归）。
	List(ctx context.Context, dir string) ([]Entry, error)
	// Walk 递归遍历所有文件。
	Walk(ctx context.Context, dir string, fn func(Entry) error) error
	// Stat 获取文件信息。
	Stat(ctx context.Context, p string) (Entry, error)
	// Exists 判断存在。
	Exists(ctx context.Context, p string) (bool, error)
	// IsDir 判断路径是否为目录。
	IsDir(ctx context.Context, p string) (bool, error)
	// MkdirAll 创建目录。
	MkdirAll(ctx context.Context, dir string) error
	// Read 打开读取。
	Read(ctx context.Context, p string) (io.ReadCloser, int64, error)
	// Write 写入（创建父目录）。
	Write(ctx context.Context, p string, r io.Reader, size int64) error
	// Rename 移动/重命名（同后端内）。
	Rename(ctx context.Context, from, to string) error
	// Remove 删除文件。
	Remove(ctx context.Context, p string) error
	// Close 释放资源。
	Close() error
}

// Manager 管理所有存储后端实例。
type Manager struct {
	backends  map[string]Backend
	mu        sync.RWMutex
	decorator func(Backend) Backend
}

func NewManager() *Manager {
	return &Manager{backends: map[string]Backend{}}
}

// Register 注册/替换一个后端。
func (m *Manager) Register(b Backend) {
	b = m.Decorate(b)
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.backends[b.ID()]; ok {
		_ = old.Close()
	}
	m.backends[b.ID()] = b
}

// Get 按 ID 获取后端。
func (m *Manager) Get(id string) (Backend, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.backends[id]
	return b, ok
}

// All 返回所有后端。
func (m *Manager) All() map[string]Backend {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.backends
}

// Remove 移除后端。
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.backends[id]; ok {
		_ = b.Close()
		delete(m.backends, id)
	}
}

// CleanPath 规范化路径：统一分隔符、压缩重复斜杠、去 ./ 片段。
// 保留前导 /（绝对路径）与 Windows 盘符（C:/...）。
func CleanPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimSpace(p)
	// 记录是否为绝对路径（以 / 开头，或 Windows 盘符 X:/）
	abs := strings.HasPrefix(p, "/") ||
		(len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':')
	segs := strings.Split(p, "/")
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if s == "" || s == "." {
			continue
		}
		out = append(out, s)
	}
	joined := strings.Join(out, "/")
	if abs && !strings.HasPrefix(joined, "/") {
		// Windows 盘符已含冒号，无需补前导斜杠；Unix 绝对路径补回
		if len(joined) >= 2 && joined[1] == ':' {
			return joined
		}
		joined = "/" + joined
	}
	return joined
}

// Join 拼接路径。
func Join(parts ...string) string {
	return CleanPath(path.Join(parts...))
}

// ErrNotFound 统一未找到错误。
type ErrNotFound struct{ P string }

func (e ErrNotFound) Error() string { return fmt.Sprintf("not found: %s", e.P) }

// IsNotFound 判断是否未找到错误。
func IsNotFound(err error) bool {
	_, ok := err.(ErrNotFound)
	return ok
}
