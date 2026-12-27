package store

import (
	"errors"
	"fmt"

	"github.com/mediasorter/mediasorter/internal/config"
)

// New 根据配置创建一个存储后端。
func New(s config.Storage) (Backend, error) {
	switch s.Type {
	case config.StorageLocal:
		if s.Path == "" {
			return nil, fmt.Errorf("本地存储必须指定 path")
		}
		return NewLocal(s.ID, s.Name, s.Path), nil
	case config.StorageWebDAV:
		if s.URL == "" {
			return nil, fmt.Errorf("WebDAV 存储必须指定 url")
		}
		return NewWebDAVWithToken(s.ID, s.Name, s.URL, s.Username, s.Password, s.Token, s.Path)
	case config.StorageSMB:
		if s.Host == "" || s.Share == "" {
			return nil, fmt.Errorf("SMB 存储必须指定 host 与 share")
		}
		return NewSMB(s.ID, s.Name, s.Host, s.Share, s.SubDir, s.Domain, s.User, s.Pass), nil
	default:
		return nil, fmt.Errorf("未知存储类型: %s", s.Type)
	}
}

// SyncAll 根据配置同步 Manager 中的后端集合。
func (m *Manager) SyncAll(storages []config.Storage) error {
	var errs []error
	for _, s := range storages {
		if !s.Enabled {
			m.Remove(s.ID)
			continue
		}
		b, err := New(s)
		if err != nil {
			// 单个存储配置异常不能阻止后续有效存储（例如自动注册的本地媒体）初始化。
			errs = append(errs, fmt.Errorf("存储 %s: %w", s.Name, err))
			continue
		}
		m.Register(b)
	}
	return errors.Join(errs...)
}
