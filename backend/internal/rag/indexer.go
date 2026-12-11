package rag

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// 后台建索引（见 docs/design/12 3.4 节）。都通过任务表执行，Agent 重启不丢任务，多个实例也不会重复做。
//
//   - kb.index_document：给文档最新版本里“没见过的片段”算向量，然后在一个事务里切换当前版本；
//   - kb.build_generation：换了向量模型后，把全部文档用新模型算一遍、建好 HNSW 索引，再切换代次；
//   - kb.maintain：每天一次，彻底删除回收站里过期的文档、清理没人用的向量和退役的代次。

// 任务种类。
const (
	JobIndexDocument   = "kb.index_document"
	JobBuildGeneration = "kb.build_generation"
	JobMaintain        = "kb.maintain"
)

// 每轮最多给多少段算向量（算完一轮就保存进度）。
const embedRound = 200

// 退役代次和没人用的向量保留几天再删（留出回退和排查的时间）。
const keepRetired = 7 * 24 * time.Hour

type indexPayload struct {
	DocumentID uint `json:"document_id"`
}

type generationPayload struct {
	GenerationID uint `json:"generation_id"`
}

func indexDedupe(docID uint) jobs.Option { return jobs.Dedupe(fmt.Sprintf("doc:%d", docID)) }

// JobHandlers 返回知识库的后台任务处理函数，交给 jobs.Worker 执行。
func (s *Service) JobHandlers() map[string]jobs.Handler {
	return map[string]jobs.Handler{
		JobIndexDocument:   s.handleIndexDocument,
		JobBuildGeneration: s.handleBuildGeneration,
		JobMaintain:        s.handleMaintain,
	}
}

// ScheduleMaintenance 排第一次定期清理（启动时调用；已经排着的话什么都不做）。
func (s *Service) ScheduleMaintenance(ctx context.Context) error {
	return s.enqueue(ctx, JobMaintain, struct{}{}, jobs.Dedupe(JobMaintain), jobs.Delay(10*time.Minute))
}

// handleIndexDocument 给文档的最新版本算向量并切换。
func (s *Service) handleIndexDocument(ctx context.Context, job *jobs.Job) error {
	var p indexPayload
	if err := job.Decode(&p); err != nil {
		return jobs.Permanent(err)
	}
	doc, err := s.findDocument(ctx, p.DocumentID, false)
	if errors.Is(err, ErrDocumentNotFound) {
		return nil // 文档已经删了，不用建索引
	}
	if err != nil {
		return err
	}
	target := latestVersionID(doc)
	if target == nil {
		return nil
	}

	// 先给使用中的代次算；有正在建设的新代次时也顺便算上（失败不要紧，建设任务最后会补算）。
	var gens []Generation
	if err := s.db.WithContext(ctx).Where("status IN ?", []string{GenActive, GenBuilding}).Find(&gens).Error; err != nil {
		return err
	}
	var embedErr error
	for i := range gens {
		err := s.embedVersion(ctx, &gens[i], *target)
		if err != nil && gens[i].Status == GenActive {
			embedErr = err
			s.log.Warn("知识库文档算向量失败，这一版先只用关键词检索", "document_id", doc.ID, "error", err)
		}
	}

	requeue := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked Document
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND deleted_at IS NULL", doc.ID).First(&locked).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		// 期间又保存了更新的版本：交给新版本的任务处理。
		if latest := latestVersionID(&locked); latest == nil || *latest != *target {
			return nil
		}
		// 按实际情况判断状态：使用中的代次（可能刚切换过）里，这一版还有几段没有向量。
		missing, err := missingEmbeddings(tx, *target)
		if err != nil {
			return err
		}
		updates := map[string]any{"current_version_id": *target, "pending_version_id": nil}
		switch {
		case missing == 0:
			updates["index_status"], updates["index_error"] = IndexOK, ""
		case embedErr != nil:
			updates["index_status"], updates["index_error"] = IndexKeywords, truncateRunes(embedErr.Error(), 300)
		default:
			// 没报错却缺向量：向量模型刚好切换了，再排一次补算。
			updates["index_status"], updates["index_error"] = IndexKeywords, "向量模型刚切换，正在补算"
			requeue = true
		}
		if err := tx.Model(&locked).Updates(updates).Error; err != nil {
			return err
		}
		return pruneChunks(tx, locked.ID, *target)
	})
	if err != nil {
		return err
	}
	if requeue {
		return s.enqueue(ctx, JobIndexDocument, indexPayload{DocumentID: doc.ID}, indexDedupe(doc.ID), jobs.Delay(5*time.Second))
	}
	return nil
}

// missingEmbeddings 返回某个版本在使用中的代次里还有几段没有向量（没有使用中的代次时返回 0）。
func missingEmbeddings(tx *gorm.DB, versionID uint) (int64, error) {
	var n int64
	err := tx.Raw(`
		SELECT count(*) FROM kb_chunks c, kb_generations g
		WHERE g.status = 'active' AND c.version_id = ?
		  AND NOT EXISTS (SELECT 1 FROM kb_embeddings e WHERE e.generation_id = g.id AND e.content_hash = c.content_hash)`,
		versionID).Scan(&n).Error
	return n, err
}

// embedItem 是一段要算向量的文字。
type embedItem struct {
	ContentHash string
	Heading     string
	Content     string
}

// embedVersion 给某个版本里在这个代次还没有向量的片段算向量。
func (s *Service) embedVersion(ctx context.Context, g *Generation, versionID uint) error {
	var items []embedItem
	if err := s.db.WithContext(ctx).Raw(`
		SELECT DISTINCT ON (c.content_hash) c.content_hash, c.heading, c.content
		FROM kb_chunks c
		WHERE c.version_id = ?
		  AND NOT EXISTS (SELECT 1 FROM kb_embeddings e WHERE e.generation_id = ? AND e.content_hash = c.content_hash)
		ORDER BY c.content_hash`, versionID, g.ID).Scan(&items).Error; err != nil {
		return err
	}
	return s.embedAndStore(ctx, g, items)
}

// embedAndStore 调向量模型算一批片段并存起来（同一个哈希已经存过的跳过）。
func (s *Service) embedAndStore(ctx context.Context, g *Generation, items []embedItem) error {
	if len(items) == 0 {
		return nil
	}
	client, err := s.embeddingFor(g)
	if err != nil {
		return err
	}
	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = embedText(it.Heading, it.Content)
	}
	vectors, err := client.Embed(ctx, texts)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i, v := range vectors {
			if len(v) != g.Dims {
				return fmt.Errorf("向量模型返回了 %d 维的向量，设置的是 %d 维", len(v), g.Dims)
			}
			if err := tx.Exec(`
				INSERT INTO kb_embeddings (generation_id, content_hash, embedding) VALUES (?, ?, ?::vector)
				ON CONFLICT DO NOTHING`, g.ID, items[i].ContentHash, vectorLiteral(v)).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// handleBuildGeneration 用新的向量模型把全部文档算一遍，建好索引后切换代次。
func (s *Service) handleBuildGeneration(ctx context.Context, job *jobs.Job) error {
	var p generationPayload
	if err := job.Decode(&p); err != nil {
		return jobs.Permanent(err)
	}
	err := s.buildGeneration(ctx, p.GenerationID)
	if err == nil || errors.Is(err, errGenerationStopped) {
		return nil
	}
	// 记下失败原因给页面看；最后一次也失败了就标成失败，使用中的代次不受影响。
	updates := map[string]any{"error": truncateRunes(err.Error(), 300)}
	if job.Attempts >= job.MaxAttempts {
		updates["status"], updates["retired_at"] = GenFailed, s.now()
	}
	if dbErr := s.db.WithContext(ctx).Model(&Generation{}).
		Where("id = ? AND status = ?", p.GenerationID, GenBuilding).Updates(updates).Error; dbErr != nil {
		s.log.Warn("记录向量重建失败原因时出错", "error", dbErr)
	}
	return err
}

// errGenerationStopped 表示代次已经不是“建设中”（被新的设置取代或停用了），任务直接结束。
var errGenerationStopped = errors.New("索引代次已经不在建设中")

func (s *Service) buildGeneration(ctx context.Context, genID uint) error {
	for pass := 0; pass < 5; pass++ {
		g, err := s.buildingGeneration(ctx, genID)
		if err != nil {
			return err
		}
		if err := s.updateProgress(ctx, g); err != nil {
			return err
		}
		// 一轮一轮地补算缺的向量，直到没有缺的。
		for {
			if g, err = s.buildingGeneration(ctx, genID); err != nil {
				return err
			}
			var items []embedItem
			if err := s.db.WithContext(ctx).Raw(`
				SELECT DISTINCT ON (c.content_hash) c.content_hash, c.heading, c.content
				FROM kb_chunks c JOIN kb_documents d ON c.version_id IN (d.current_version_id, d.pending_version_id)
				WHERE d.deleted_at IS NULL
				  AND NOT EXISTS (SELECT 1 FROM kb_embeddings e WHERE e.generation_id = ? AND e.content_hash = c.content_hash)
				ORDER BY c.content_hash
				LIMIT ?`, g.ID, embedRound).Scan(&items).Error; err != nil {
				return err
			}
			if len(items) == 0 {
				break
			}
			if err := s.embedAndStore(ctx, g, items); err != nil {
				return err
			}
			if err := s.updateProgress(ctx, g); err != nil {
				return err
			}
		}
		if err := s.ensureVectorIndex(ctx, g); err != nil {
			return err
		}
		activated, err := s.activateGeneration(ctx, genID)
		if err != nil || activated {
			return err
		}
		// 切换前发现又有新片段（建索引期间有人保存了文档）：再补一轮。
	}
	return errors.New("文档一直在变化，向量重建没能完成，稍后会自动重试")
}

// buildingGeneration 读一个建设中的代次；已经不在建设中时返回 errGenerationStopped。
func (s *Service) buildingGeneration(ctx context.Context, id uint) (*Generation, error) {
	var g Generation
	err := s.db.WithContext(ctx).Where("id = ? AND status = ?", id, GenBuilding).First(&g).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errGenerationStopped
	}
	return &g, err
}

// updateProgress 更新重建进度（需要算的片段数和已经算好的片段数），页面上显示进度条。
func (s *Service) updateProgress(ctx context.Context, g *Generation) error {
	return s.db.WithContext(ctx).Exec(`
		WITH needed AS (
			SELECT DISTINCT c.content_hash FROM kb_chunks c
			JOIN kb_documents d ON c.version_id IN (d.current_version_id, d.pending_version_id)
			WHERE d.deleted_at IS NULL
		)
		UPDATE kb_generations SET
			total = (SELECT count(*) FROM needed),
			done  = (SELECT count(*) FROM needed n JOIN kb_embeddings e ON e.generation_id = ? AND e.content_hash = n.content_hash),
			error = ''
		WHERE id = ?`, g.ID, g.ID).Error
}

// vectorIndexName 是某个代次的 HNSW 索引名。
func vectorIndexName(genID uint) string { return fmt.Sprintf("kb_embeddings_gen_%d", genID) }

// ensureVectorIndex 给代次建一个带维度的 HNSW 部分索引（已经有了就跳过）。
// 代次 ID 和维度都是程序生成的整数，可以安全地拼进 SQL（DDL 不能用参数）。
func (s *Service) ensureVectorIndex(ctx context.Context, g *Generation) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if s.features.AvoidParallelBuild {
			// pgvector < 0.8.2 并行建 HNSW 索引有漏洞（CVE-2026-3172），只在这个事务里关掉并行。
			if err := tx.Exec("SET LOCAL max_parallel_maintenance_workers = 0").Error; err != nil {
				return err
			}
		}
		return tx.Exec(fmt.Sprintf(
			`CREATE INDEX IF NOT EXISTS %s ON kb_embeddings USING hnsw ((embedding::vector(%d)) vector_cosine_ops) WHERE generation_id = %d`,
			vectorIndexName(g.ID), g.Dims, g.ID)).Error
	})
}

// activateGeneration 在一个事务里把建设中的代次设为使用中、旧代次设为退役。
// 切换前再确认一次没有缺向量的片段；有缺的返回 false，由调用方再补一轮。
func (s *Service) activateGeneration(ctx context.Context, genID uint) (bool, error) {
	activated := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var gens []Generation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("status IN ?", []string{GenActive, GenBuilding}).Find(&gens).Error; err != nil {
			return err
		}
		stillBuilding := false
		for _, g := range gens {
			if g.ID == genID && g.Status == GenBuilding {
				stillBuilding = true
			}
		}
		if !stillBuilding {
			return errGenerationStopped
		}
		var missing int64
		if err := tx.Raw(`
			SELECT count(*) FROM kb_chunks c JOIN kb_documents d ON c.version_id IN (d.current_version_id, d.pending_version_id)
			WHERE d.deleted_at IS NULL
			  AND NOT EXISTS (SELECT 1 FROM kb_embeddings e WHERE e.generation_id = ? AND e.content_hash = c.content_hash)`,
			genID).Scan(&missing).Error; err != nil {
			return err
		}
		if missing > 0 {
			return nil
		}
		now := s.now()
		if err := tx.Model(&Generation{}).Where("status = ?", GenActive).
			Updates(map[string]any{"status": GenRetired, "retired_at": now}).Error; err != nil {
			return err
		}
		if err := tx.Model(&Generation{}).Where("id = ?", genID).
			Updates(map[string]any{"status": GenActive, "activated_at": now, "error": ""}).Error; err != nil {
			return err
		}
		// 全部当前版本都有新向量了：之前“向量未建好”的文档恢复正常（还有待生效版本的由它们自己的任务处理）。
		if err := tx.Model(&Document{}).
			Where("index_status = ? AND pending_version_id IS NULL AND deleted_at IS NULL", IndexKeywords).
			Updates(map[string]any{"index_status": IndexOK, "index_error": ""}).Error; err != nil {
			return err
		}
		activated = true
		return nil
	})
	if err == nil && activated {
		s.log.Info("知识库已切换到新的向量模型", "generation_id", genID)
	}
	return activated, err
}

// handleMaintain 每天一次的清理，做完后排下一次。
func (s *Service) handleMaintain(ctx context.Context, _ *jobs.Job) error {
	if err := s.maintain(ctx); err != nil {
		return err
	}
	return s.enqueue(ctx, JobMaintain, struct{}{}, jobs.Dedupe(JobMaintain), jobs.Delay(24*time.Hour))
}

// maintain 做一次清理：
//  1. 彻底删除回收站里超过保留天数的文档；
//  2. 删除退役或失败超过 7 天的代次（连同它们的向量和 HNSW 索引）；
//  3. 删除 7 天前算的、已经没有任何片段在用的向量；
//  4. 给“向量未建好”的文档重新排一次建索引；
//  5. 清理 7 天前已经结束的后台任务记录。
func (s *Service) maintain(ctx context.Context) error {
	settings, err := s.retrieval(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	db := s.db.WithContext(ctx)

	var expired []uint
	if err := db.Model(&Document{}).Where("deleted_at < ?", now.Add(-time.Duration(settings.PurgeDays)*24*time.Hour)).
		Pluck("id", &expired).Error; err != nil {
		return err
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return purgeDocuments(tx, expired) }); err != nil {
		return err
	}

	var oldGens []uint
	if err := db.Model(&Generation{}).Where("status IN ? AND retired_at < ?", []string{GenRetired, GenFailed}, now.Add(-keepRetired)).
		Pluck("id", &oldGens).Error; err != nil {
		return err
	}
	for _, id := range oldGens {
		if err := db.Exec("DROP INDEX IF EXISTS " + vectorIndexName(id)).Error; err != nil {
			return err
		}
		if err := db.Delete(&Generation{}, id).Error; err != nil {
			return err
		}
	}

	res := db.Exec(`
		DELETE FROM kb_embeddings e
		WHERE e.created_at < ? AND NOT EXISTS (SELECT 1 FROM kb_chunks c WHERE c.content_hash = e.content_hash)`,
		now.Add(-keepRetired))
	if res.Error != nil {
		return res.Error
	}

	if s.hasActiveGeneration(ctx) {
		var partial []uint
		if err := db.Model(&Document{}).Where("index_status = ? AND deleted_at IS NULL", IndexKeywords).
			Pluck("id", &partial).Error; err != nil {
			return err
		}
		for _, id := range partial {
			s.queueIndex(ctx, id)
		}
	}

	if cleaner, ok := s.queue.(interface {
		Cleanup(context.Context, time.Duration) (int64, error)
	}); ok {
		if _, err := cleaner.Cleanup(ctx, keepRetired); err != nil {
			return err
		}
	}
	// 原件：彻底删除的文档、过期没发出去的聊天附件，它们的原件没人引用了就删掉。
	files, err := s.files.GC(ctx)
	if err != nil {
		return err
	}
	s.log.Info("知识库定期清理完成", "purged_documents", len(expired), "dropped_generations", len(oldGens),
		"orphan_embeddings", res.RowsAffected, "orphan_files", files)
	return nil
}
