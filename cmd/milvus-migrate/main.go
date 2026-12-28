// milvus-migrate copies Milvus collections or backfills PostgreSQL.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"

	milvusRepo "github.com/Tencent/WeKnora/internal/application/repository/retriever/milvus"
	client "github.com/milvus-io/milvus/client/v2/milvusclient"
)

// An explicitly empty --password= clears the environment default.
func applyPasswordDefault(flags *flag.FlagSet, password *string) {
	passwordSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "password" {
			passwordSet = true
		}
	})
	if !passwordSet {
		*password = os.Getenv("MILVUS_PASSWORD")
	}
}

func hasPGOnlyFlag(flags *flag.FlagSet) bool {
	found := false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dry-run", "dimension", "samples":
			found = true
		}
	})
	return found
}

func main() {
	sourceDefault := strings.TrimSpace(os.Getenv("MILVUS_COLLECTION"))
	if sourceDefault == "" {
		sourceDefault = "weknora_embeddings"
	}
	targetDefault := sourceDefault + "_multilingual"

	source := flag.String("source", sourceDefault, "旧 Collection 前缀，例如 weknora_embeddings")
	target := flag.String("target", targetDefault, "新 Collection 前缀，例如 weknora_embeddings_multilingual")
	address := flag.String("address", envOr("MILVUS_ADDRESS", "localhost:19530"), "Milvus 地址")
	username := flag.String("username", os.Getenv("MILVUS_USERNAME"), "Milvus 用户名")
	// flag.PrintDefaults must never expose the environment's password.
	password := flag.String("password", "", "Milvus 密码，默认从 MILVUS_PASSWORD 读取")
	database := flag.String("database", os.Getenv("MILVUS_DB_NAME"), "Milvus 数据库名")
	metric := flag.String(
		"metric-type",
		strings.TrimSpace(os.Getenv("MILVUS_METRIC_TYPE")),
		"稠密向量距离：IP、COSINE 或 L2；省略则沿用源 Collection",
	)
	batchSize := flag.Int("batch-size", 64, "每批迁移的行数；文本较长时可进一步调小")
	toPG := flag.Bool("to-pg", false, "将指定维度的 Milvus 数据回填到 DB_URL 指向的 PostgreSQL")
	dryRun := flag.Bool("dry-run", false, "配合 --to-pg 只读核对，不写入")
	verify := flag.Bool("verify-parity", false, "只读对比 Milvus 与 PostgreSQL 的行数、向量与 BM25 Top-10")
	dimension := flag.Int("dimension", 2560, "PostgreSQL 模式的源 Collection 维度后缀")
	samples := flag.Int("samples", 10, "每个知识库的查询样本数")
	flag.Parse()
	applyPasswordDefault(flag.CommandLine, password)

	pgMode := *toPG || *verify
	if !pgMode && (*dryRun || hasPGOnlyFlag(flag.CommandLine)) {
		log.Fatal("--dry-run、--dimension 和 --samples 必须配合 --to-pg 或 --verify-parity，未执行迁移")
	}
	if flag.NArg() != 0 {
		log.Fatal("不支持位置参数，请使用 --help 查看选项")
	}
	if pgMode {
		if strings.TrimSpace(*source) == "" || *batchSize < 1 || *batchSize > 1000 ||
			*dimension < 1 || *dimension > 16000 || *samples < 1 || *samples > 1000 {
			log.Fatal("请检查源名称、批大小 (1-1000)、维度 (1-16000) 和样本数 (1-1000)")
		}
		if os.Getenv("AUTO_MIGRATE") == "true" {
			log.Fatal("请设置 AUTO_MIGRATE=false，禁止检索时自动建索引")
		}
	}
	metricType, err := milvusRepo.ParseMetricType(*metric)
	if err != nil {
		log.Fatal(err)
	}
	if !pgMode && strings.TrimSpace(*source) == strings.TrimSpace(*target) {
		log.Fatal("--source 和 --target 必须不同；迁移只会复制到新 Collection，不会覆盖旧 Collection")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 30*time.Second)
	milvusClient, err := client.New(connectCtx, &client.ClientConfig{
		Address:  *address,
		Username: *username,
		Password: *password,
		DBName:   *database,
	})
	cancelConnect()
	if err != nil {
		log.Fatalf("连接 Milvus 失败：%v", err)
	}
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelClose()
		if err := milvusClient.Close(closeCtx); err != nil {
			log.Printf("关闭 Milvus 连接失败：%v", err)
		}
	}()

	if pgMode {
		options := pgOptions{
			source: strings.TrimSpace(*source), dimension: *dimension, batch: *batchSize,
			verify: *verify, dryRun: *dryRun, samples: *samples,
		}
		if err := runPostgres(ctx, milvusClient, options); err != nil {
			log.Fatal(err)
		}
		return
	}

	summary, err := milvusRepo.MigrateLegacyCollections(ctx, milvusClient, milvusRepo.MultilingualMigrationOptions{
		SourceCollectionBaseName: *source,
		TargetCollectionBaseName: *target,
		MetricType:               metricType,
		BatchSize:                *batchSize,
	})
	if err != nil {
		log.Fatalf(
			"迁移失败（已检查 %d 个 Collection，已复制 %d 个 Collection、%d 行）：%v",
			summary.ExaminedCollections,
			summary.MigratedCollections,
			summary.MigratedRows,
			err,
		)
	}
	fmt.Printf(
		"迁移完成：检查 %d 个 Collection，复制 %d 个 Collection、%d 行。旧 Collection 保留未删除。\n",
		summary.ExaminedCollections,
		summary.MigratedCollections,
		summary.MigratedRows,
	)
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
