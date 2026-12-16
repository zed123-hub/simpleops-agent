package httpapi

import "github.com/gin-gonic/gin"

// registerKnowledgeRoutes 注册知识库页面用的接口（目录、文档、检索、设定、评估、Git 同步），只有知识库平台有。
func (h *Handlers) registerKnowledgeRoutes(api, operator, admin *gin.RouterGroup) {
	{
		// 知识库：目录（每个库一棵树；通用库里的要管理员，见 knowledge_library.go）
		api.GET("/knowledge/folders", h.listKBFolders)
		operator.POST("/knowledge/folders", h.createKBFolder)
		//    从 Git 同步的文件夹只读（knowledge_sync.go）：同步建出的子文件夹不能改名移动，含同步文件夹的目录不能删、不能换库。
		operator.PATCH("/knowledge/folders/:id", h.guardKBFolder, h.guardSyncedSubfolder, h.renameKBFolder)
		operator.POST("/knowledge/folders/:id/move", h.guardKBFolder, h.guardSyncedSubfolder, h.moveKBFolder)
		operator.DELETE("/knowledge/folders/:id", h.guardKBFolder, h.guardSyncedTree, h.deleteKBFolder)
		admin.POST("/knowledge/folders/:id/library", h.guardSyncedTree, h.moveKBFolderLibrary)
		// 知识库：文档
		api.GET("/knowledge/documents", h.listKBDocuments)
		api.GET("/knowledge/documents/:id", h.getKBDocument)
		api.GET("/knowledge/documents/:id/versions", h.listKBVersions)
		api.GET("/knowledge/documents/:id/versions/:no", h.getKBVersion)
		api.GET("/knowledge/documents/:id/versions/:no/file", h.getKBVersionFile)
		api.GET("/knowledge/documents/:id/versions/:no/file/info", h.getKBVersionFileInfo)
		api.GET("/knowledge/documents/:id/versions/:no/sheet", h.getKBVersionSheet)
		api.GET("/knowledge/documents/:id/versions/:no/diagram", h.getKBVersionDiagram)
		operator.POST("/knowledge/documents", h.createKBDocument)
		operator.POST("/knowledge/upload", h.uploadKBDocuments)
		kbDoc := operator.Group("", h.guardKBDocument) // 改已有文档：通用库里的要管理员
		//    同步来的文档只读：改正文、移动、删除、恢复、恢复旧版本、换库都只能在 Git 上做；说明信息照常改。
		kbDoc.PUT("/knowledge/documents/:id/content", h.guardSyncedDocument, h.saveKBContent)
		kbDoc.PATCH("/knowledge/documents/:id", h.updateKBMeta)
		kbDoc.POST("/knowledge/documents/:id/move", h.guardSyncedDocument, h.moveKBDocument)
		kbDoc.POST("/knowledge/documents/:id/verify", h.runDocumentAction(verifyDocument))
		kbDoc.POST("/knowledge/documents/:id/publish", h.runDocumentAction(publishDocument))
		kbDoc.POST("/knowledge/documents/:id/reject", h.guardSyncedDocument, h.runDocumentAction(rejectDocument))
		kbDoc.DELETE("/knowledge/documents/:id", h.guardSyncedDocument, h.runDocumentAction(deleteDocument))
		kbDoc.POST("/knowledge/documents/:id/restore", h.guardSyncedDocument, h.runDocumentAction(restoreDocument))
		kbDoc.POST("/knowledge/documents/:id/reindex", h.reindexKBDocument)
		kbDoc.POST("/knowledge/documents/:id/reparse", h.reparseKBDocument)
		kbDoc.POST("/knowledge/documents/:id/versions/:no/restore", h.guardSyncedDocument, h.restoreKBVersion)
		admin.POST("/knowledge/documents/:id/library", h.guardSyncedDocument, h.moveKBDocumentLibrary)
		api.GET("/knowledge/trash", h.listKBTrash)
		kbDoc.DELETE("/knowledge/trash/:id", h.runDocumentAction(purgeDocument))
		// 知识库：检索、引用状态
		// 知识库更新策略：文件夹绑定 Git 仓库目录（knowledge_sync.go）
		if h.GitSync != nil {
			api.GET("/knowledge/git-sources", h.listGitSources)
			api.GET("/knowledge/git-sources/:id", h.getGitSource)
			admin.POST("/knowledge/git-sources", h.createGitSource)
			admin.POST("/knowledge/git-sources/test", h.testGitSource)
			admin.PUT("/knowledge/git-sources/:id", h.updateGitSource)
			admin.DELETE("/knowledge/git-sources/:id", h.deleteGitSource)
			operator.POST("/knowledge/git-sources/:id/sync", h.syncGitSource)
			api.GET("/knowledge/git-sources/:id/runs", h.listGitRuns)
			api.GET("/knowledge/git-sources/:id/runs/:run", h.getGitRun)
		}

		api.POST("/knowledge/search", h.searchKB)
		api.POST("/knowledge/citations", h.citationStatus)
		// 设定 › 知识库（查看谁都可以，修改要管理员）
		api.GET("/knowledge/settings", h.getKBSettings)
		admin.POST("/knowledge/settings/embedding/test", h.testKBEmbedding)
		admin.PUT("/knowledge/settings/embedding", h.saveKBEmbedding)
		admin.DELETE("/knowledge/settings/embedding", h.disableKBEmbedding)
		admin.POST("/knowledge/settings/rerank/test", h.testKBRerank)
		admin.PUT("/knowledge/settings/rerank", h.saveKBRerank)
		admin.POST("/knowledge/settings/vision/test", h.testKBVision)
		admin.PUT("/knowledge/settings/vision", h.saveKBVision)
		admin.POST("/knowledge/settings/vision/describe-existing", h.describeKBImages)
		admin.PUT("/knowledge/settings/retrieval", h.saveKBRetrieval)
		// 检索评估
		api.GET("/knowledge/eval-cases", h.listKBEvalCases)
		operator.POST("/knowledge/eval-cases", h.createKBEvalCase)
		operator.PUT("/knowledge/eval-cases/:id", h.updateKBEvalCase)
		operator.DELETE("/knowledge/eval-cases/:id", h.deleteKBEvalCase)
		operator.POST("/knowledge/eval/run", h.runKBEval)
	}
}
