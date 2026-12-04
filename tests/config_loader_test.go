package tests

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/treeyh/raindrop/consts"
)

func TestLoadTestConfigFromFileAndEnvOverride(t *testing.T) {
	// 1. 配置文件不存在且无环境变量时回退默认值
	t.Setenv("RAINDROP_TEST_CONFIG", filepath.Join(t.TempDir(), "not_exists.json"))
	t.Setenv("RAINDROP_TEST_DB_TYPE", "")
	t.Setenv("RAINDROP_TEST_DB_URL", "")
	t.Setenv("RAINDROP_TEST_TABLE_NAME", "")

	cfg := getTestConfig()
	if cfg.DbType != consts.DbTypePostgreSQL || cfg.DbUrl != "" || cfg.TableName != tableName {
		t.Fatalf("unexpected default test config: %+v", cfg)
	}
	if got := getTestTableName(); got != tableName {
		t.Fatalf("getTestTableName default = %q, want %q", got, tableName)
	}

	// 2. 从 test_config.local.json（通过 RAINDROP_TEST_CONFIG 指定路径）正确加载
	cfgPath := filepath.Join(t.TempDir(), "test_config.local.json")
	content := `{
  "dbType": "mysql",
  "dbUrl": "user:pass@tcp(127.0.0.1:3306)/raindrop_test?charset=utf8mb4&parseTime=True&loc=Local",
  "tableName": "soc_raindrop_worker_local"
}`
	if err := os.WriteFile(cfgPath, []byte(content), 0600); err != nil {
		t.Fatalf("write temp config failed: %v", err)
	}
	t.Setenv("RAINDROP_TEST_CONFIG", cfgPath)

	cfg = getTestConfig()
	if cfg.DbType != consts.DbTypeMySql {
		t.Fatalf("DbType from file = %q, want %q", cfg.DbType, consts.DbTypeMySql)
	}
	wantURL := "user:pass@tcp(127.0.0.1:3306)/raindrop_test?charset=utf8mb4&parseTime=True&loc=Local"
	if cfg.DbUrl != wantURL {
		t.Fatalf("DbUrl from file = %q, want %q", cfg.DbUrl, wantURL)
	}
	if cfg.TableName != "soc_raindrop_worker_local" || getTestTableName() != "soc_raindrop_worker_local" {
		t.Fatalf("TableName from file = %q / %q, want soc_raindrop_worker_local", cfg.TableName, getTestTableName())
	}

	// 3. 环境变量优先级高于配置文件
	t.Setenv("RAINDROP_TEST_DB_TYPE", consts.DbTypePostgreSQL)
	t.Setenv("RAINDROP_TEST_DB_URL", "postgres://u:p@127.0.0.1:5432/override_db?sslmode=disable")
	t.Setenv("RAINDROP_TEST_TABLE_NAME", "override_tbl")

	cfg = getTestConfig()
	if cfg.DbType != consts.DbTypePostgreSQL ||
		cfg.DbUrl != "postgres://u:p@127.0.0.1:5432/override_db?sslmode=disable" ||
		cfg.TableName != "override_tbl" ||
		getTestTableName() != "override_tbl" {
		t.Fatalf("env override failed, got config=%+v table=%q", cfg, getTestTableName())
	}
}
