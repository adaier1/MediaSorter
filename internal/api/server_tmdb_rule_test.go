package api

import (
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
)

func TestValidateRuleTMDBUsage(t *testing.T) {
	off := config.Config{TMDB: config.TMDBConfig{Enabled: false, APIKey: "k"}}
	onNoKey := config.Config{TMDB: config.TMDBConfig{Enabled: true, APIKey: "  "}}
	on := config.Config{TMDB: config.TMDBConfig{Enabled: true, APIKey: "v3key"}}

	ruleTMDB := config.Rule{
		DirTemplateMovie:  "{{title}}({{year}}){{{tmdb_id}}}",
		NameTemplateMovie: "{{title}} ({{year}})",
	}
	rulePlain := config.Rule{
		DirTemplateMovie:  "{{title}}({{year}})",
		NameTemplateMovie: "{{title}} [tmdb={{tmdb_id}}]",
	}

	if err := validateRuleTMDBUsage(&ruleTMDB, off); err == nil {
		t.Error("TMDB 未启用时目录模板含 tmdb_id 应被拒绝")
	}
	if err := validateRuleTMDBUsage(&rulePlain, off); err == nil {
		t.Error("TMDB 未启用时文件名模板含 tmdb_id 应被拒绝")
	}
	if err := validateRuleTMDBUsage(&ruleTMDB, onNoKey); err == nil {
		t.Error("启用但无 API Key 视同未启用，应被拒绝")
	}
	if err := validateRuleTMDBUsage(&ruleTMDB, on); err != nil {
		t.Errorf("TMDB 启用时含 tmdb_id 模板应放行: %v", err)
	}
	if err := validateRuleTMDBUsage(&rulePlain, off); err == nil {
		t.Error("通用占位符 {{tmdb_id}} 也应被检出")
	}
	if !ruleTemplatesUseTMDB(&config.Rule{DirTemplate: "a{{tmdb_id}}b"}) {
		t.Error("旧版通用 dir_template 应参与检查")
	}
	if ruleTemplatesUseTMDB(&config.Rule{MoveTo: "local:/x/{{tmdb_id}}"}) {
		t.Error("move_to 不在拦截范围")
	}
}
