// Package httpapi 是 HTTP 接口层（基于 Gin）。
//
// 这一层只做三件事：
//  1. 校验请求参数，转换成业务参数；
//  2. 调用业务服务（chat、rag 知识库、inventory 等）；
//  3. 把结果转成 JSON 或 SSE 返回。
//
// 这里不写业务逻辑。所有接口都以 /api/v1 开头。
package httpapi

import (
	"io/fs"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/capability"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/credstore"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/devwork"
	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbsync"
	"github.com/zed123-hub/simpleops-agent/internal/llm"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/runsettings"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/task"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// Handlers 汇总接口层需要的业务服务。
type Handlers struct {
	Chat        *chat.Service
	Knowledge   *rag.Service    // RAG 知识库
	GitSync     *kbsync.Service // 知识库更新策略：文件夹绑定 Git 仓库目录（为 nil 时不提供）
	Inventory   *inventory.Inventory
	Editor      *inventory.Editor // 资源登记的增删改
	Credentials *credstore.Store  // 网页上交给 Agent 的凭据（只写不读）
	Models      *llm.Service      // 模型配置（可以有多个）
	Usage       *usage.Service    // token 用量统计（为 nil 时不提供）
	Incidents   *incident.Service // 故障：告警接入、自动调查、人工解决
	Tasks       *task.Service     // 任务：定时 / 一次性、事件触发和推送入口
	DevWorks    *devwork.Service  // 运维开发助手（docs/design/27，为 nil 时不提供）
	// 设定页面：工具开关、技能；MCP 用来在页面上“检查连接”（为 nil 时不检查）。
	Capabilities *capability.Service
	Skills       *skill.Service
	MCP          *mcpclient.Manager
	// Notify 是通知渠道和按环境的通知规则（设定 › 通知、资源管理 › 环境卡片；为 nil 时不提供）。
	Notify *notify.Service
	// Access 是登录、账号、角色和操作日志。为 nil 时不校验（仅限本机开发和测试），所有人都当根账号。
	Access *access.Service
	// Database 返回“设定 › 数据库”页面的信息（为 nil 时不提供）。
	Database DatabaseInfo
	// DBSwitch 是更换数据库地址（为 nil 时不提供）。
	DBSwitch *dbswitch.Switcher
	// ProductDocs 是官方文档（使用手册）的来源，给头像菜单和来源预览用（为 nil 时不提供）。
	ProductDocs *productdocs.Docs
	// RunSettings 是“设定 › 并发与重试”（为 nil 时不提供）。
	RunSettings *runsettings.Service
	// VendorDocs 是“设定 › 联网资料”（联网查官方资料；为 nil 时不提供）。
	VendorDocs *vendordocs.Service
	Web        fs.FS // 网页文件（编进程序的，或开发时的 frontend/dist），为 nil 表示不提供网页
	// TrustedProxies 是可信反向代理（config.yaml 的 server.trusted_proxies）。只有从这些地址来的请求才认
	// X-Forwarded-For / X-Real-IP；为空时一律用 TCP 连接的地址（登录限速、操作日志的来源都靠它）。
	TrustedProxies []string
}

// NewRouter 注册所有路由。
func NewRouter(h *Handlers) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.MaxMultipartMemory = 8 << 20 // 上传的文件超过 8MB 的部分先写临时文件，不占内存
	// gin 默认相信所有来源的 X-Forwarded-For，谁都能伪造来源地址：只相信配置里的反向代理（为空就谁都不信）。
	if err := router.SetTrustedProxies(h.TrustedProxies); err != nil {
		log.Printf("警告：server.trusted_proxies 写法不对（%v），不认任何 X-Forwarded-For", err)
		router.SetTrustedProxies(nil)
	}
	router.Use(gin.Recovery(), requestLogger())

	// 健康检查：不需要登录，供部署脚本和监控探测。
	router.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })

	// 告警接收：监控系统推送告警用，校验的是每个告警来源自己的令牌，不是网页登录。
	router.POST("/api/v1/alerts/:project/:env/:source", h.receiveAlerts)
	// 外部 job 推送结果：同样校验每个推送入口自己的令牌，触发条件符合的事件任务。
	router.POST("/api/v1/task-hooks/:project/:env/:hook", h.receiveTaskHook)

	// 登录：不需要登录（限制了试密码的次数，见 access/limiter.go）。
	router.POST("/api/v1/auth/login", h.login)

	// 其它接口都要登录（浏览器的会话令牌，或服务器上脚本用的安装令牌）。
	// 按角色分三组：只读（viewer）、运维（operator）、管理员（admin）；用户管理只有根账号能用。
	// auditFallback 给修改类操作补写操作日志。
	api := router.Group("/api/v1", h.authenticate(), h.auditFallback())
	operator := api.Group("", need(access.RoleOperator))
	admin := api.Group("", need(access.RoleAdmin))
	root := api.Group("", needRoot())
	{
		// 自己：当前账号、改密码、退出登录（还没改初始密码时也能用）
		api.GET("/me", h.getMe)
		api.PUT("/me/password", h.changeMyPassword)
		api.GET("/me/onboarding", h.getMyOnboarding) // 首次使用引导的进度
		api.PUT("/me/onboarding", h.putMyOnboarding)
		api.POST("/auth/logout", h.logout)

		// 系统信息与资源登记（查看）
		api.GET("/info", h.getInfo)
		api.GET("/product-docs", h.getProductDocsInfo)            // 官方文档：是否可用、网上的地址
		api.GET("/product-docs/pages/:name", h.getProductDocPage) // 官方文档的一页（右侧预览用）
		api.GET("/scopes", h.listScopes)
		api.GET("/resources", h.listResources)

		// 资源管理（修改）与凭据（只写不读）
		admin.GET("/inventory", h.getInventory)
		admin.PUT("/inventory", h.replaceInventory)
		admin.POST("/inventory/changes", h.changeInventory)
		admin.POST("/inventory/move", h.moveInventory) // 搬服务器（连同勾选的中间件、MCP、告警来源）
		admin.POST("/mcp/probe", h.probeMCP)
		admin.POST("/hosts/probe", h.probeHost)             // 服务器测试连接：先拿指纹核对，再用只读账号跑查看命令
		admin.POST("/middlewares/probe", h.probeMiddleware) // Prometheus 测试连接
		admin.POST("/credentials/keypair", h.createKeypair) // Agent 生成 SSH 钥匙，只返回公钥
		admin.GET("/credentials", h.listCredentials)
		admin.PUT("/credentials/:name", h.putCredential)
		admin.DELETE("/credentials/:name", h.deleteCredential)

		// 模型（可以配多个，一个默认；会话选模型见 PATCH /conversations/:id 的 model_id）与 token 用量
		api.GET("/model/providers", h.listProviders)
		api.GET("/model/profiles", h.listModelProfiles)
		admin.POST("/model/profiles", h.createModelProfile)
		admin.PUT("/model/profiles/:id", h.updateModelProfile)
		admin.DELETE("/model/profiles/:id", h.deleteModelProfile)
		admin.PUT("/model/profiles/:id/default", h.setDefaultModel)
		admin.POST("/model/test", h.testModelSettings)
		admin.POST("/model/models", h.listRemoteModels)
		api.GET("/usage", h.getUsage)
		api.GET("/usage/timeline", h.getUsageTimeline)

		// 会话、文件夹与提问（只读角色也能提问，所以会话管理放在 api 组）。
		// 普通会话和文件夹只有主人能用，故障调查会话全队共享（规则见 chat/actor.go）。
		api.POST("/conversations", h.createConversation)
		api.GET("/conversations", h.listConversations)
		api.PATCH("/conversations/:id", h.updateConversation)
		api.DELETE("/conversations/:id", h.deleteConversation)
		api.GET("/conversations/:id/messages", h.listMessages)
		api.POST("/conversations/:id/messages", h.askQuestion)  // 开始回答并以 SSE 推送进度（回答在后台进行）
		api.GET("/conversations/:id/turn", h.getTurn)           // 进行中的回答
		api.GET("/conversations/:id/turn/events", h.turnEvents) // 重新订阅进行中的回答（SSE）
		api.POST("/conversations/:id/turn/stop", h.stopTurn)    // 停止（只能停自己问的）
		api.POST("/attachments", h.uploadAttachment)            // 聊天附件（先传好，提问时带上编号）
		api.GET("/attachments/:id", h.getAttachment)
		api.GET("/attachments/:id/file", h.getAttachmentFile)
		api.GET("/attachments/:id/sheet", h.getAttachmentSheet)
		api.GET("/attachments/:id/diagram", h.getAttachmentDiagram)
		api.DELETE("/attachments/:id", h.deleteAttachment)
		api.GET("/folders", h.listFolders)
		api.POST("/folders", h.createFolder)
		api.PATCH("/folders/:id", h.renameFolder)
		api.DELETE("/folders/:id", h.deleteFolder)

		// 设定：工具开关（只能收紧）、技能，以及文件夹默认技能、会话上指定/排除的技能
		api.GET("/capabilities", h.listCapabilities)
		admin.PUT("/capabilities", h.setCapability)
		api.GET("/skills", h.listSkills)
		operator.POST("/skills", h.createSkill)
		operator.PUT("/skills/:id", h.updateSkill)
		operator.PATCH("/skills/:id", h.switchSkill)
		operator.DELETE("/skills/:id", h.deleteSkill)
		api.GET("/folders/:id/skills", h.getFolderSkills)
		operator.PUT("/folders/:id/skills", h.putFolderSkills)
		api.GET("/conversations/:id/skills", h.getConversationSkills)
		api.PUT("/conversations/:id/skills/:skillId", h.putConversationSkill)

		// 故障（告警自动调查的结果，人工确认原因后解决）
		api.GET("/incidents", h.listIncidents)
		api.GET("/incidents/:id", h.getIncident)
		operator.POST("/incidents/:id/resolve", h.resolveIncident)
		operator.POST("/incidents/:id/investigate", h.investigateIncident)
		operator.POST("/incidents/:id/draft", h.draftIncident)
		operator.POST("/incidents/:id/split", h.splitIncident)
		operator.POST("/incidents/merge", h.mergeIncidents)
		api.GET("/silences", h.listSilences)
		operator.POST("/silences", h.createSilence)
		operator.POST("/silences/:id/cancel", h.cancelSilence)
		api.GET("/alert-sources", h.listAlertSources)

		// 任务（定时 / 一次性）：看：所有人；建、改、删、启停、试跑、立即运行：运维
		api.GET("/tasks", h.listTasks)
		api.GET("/tasks/:id", h.getTask)
		api.GET("/tasks/:id/runs/:run", h.getTaskRun)
		api.POST("/tasks/schedule-preview", h.previewSchedule)
		operator.POST("/tasks/draft", h.draftTask)
		operator.POST("/tasks", h.createTask)
		operator.PUT("/tasks/:id", h.updateTask)
		operator.DELETE("/tasks/:id", h.deleteTask)
		operator.POST("/tasks/:id/trial", h.taskAction("trial"))
		operator.POST("/tasks/:id/run", h.taskAction("run"))
		operator.POST("/tasks/:id/enable", h.taskAction("enable"))
		operator.POST("/tasks/:id/pause", h.taskAction("pause"))
		operator.GET("/task-hooks", h.listTaskHooks)
		admin.POST("/task-hooks", h.createTaskHook)
		admin.DELETE("/task-hooks/:id", h.deleteTaskHook)

		// 运维开发助手（开发单、阶段起草、定稿、发布进知识库）：看：所有人；改：运维（devwork_handler.go）
		if h.DevWorks != nil {
			h.registerDevWorkRoutes(api, operator)
		}

		// 通知渠道（管理员，全局）和按环境的通知规则（看：所有人；改：管理员）
		api.GET("/notify/kinds", h.notifyKinds)
		admin.GET("/notify/channels", h.listNotifyChannels)
		admin.POST("/notify/channels", h.createNotifyChannel)
		admin.POST("/notify/channels/test", h.testNotifyChannel)
		admin.PUT("/notify/channels/:id", h.updateNotifyChannel)
		admin.PATCH("/notify/channels/:id", h.switchNotifyChannel)
		admin.DELETE("/notify/channels/:id", h.deleteNotifyChannel)
		api.GET("/notify/rules", h.listNotifyRules)
		admin.PUT("/notify/rules", h.saveNotifyRules)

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

		// 用户管理（只有根账号）
		root.GET("/users", h.listUsers)
		root.POST("/users", h.createUser)
		root.PATCH("/users/:id", h.updateUser)
		root.PUT("/users/:id/password", h.resetUserPassword)

		// 并发与重试（管理员）：同时回答上限、模型限流时自动重试几次，保存后立即生效
		admin.GET("/settings/runtime", h.getRunSettings)
		admin.PUT("/settings/runtime", h.saveRunSettings)

		// 联网资料（管理员）：开关、来源目录、试查
		admin.GET("/settings/vendor-docs", h.getVendorDocs)
		admin.PUT("/settings/vendor-docs", h.saveVendorDocs)
		admin.POST("/settings/vendor-docs/test", h.testVendorDocs)

		// 操作日志、数据库信息（管理员）
		admin.GET("/audit-logs", h.listAuditLogs)
		admin.GET("/database", h.getDatabaseInfo)
		// 更换数据库地址：管理员能看进度和存储位置，测试和切换只有根账号
		admin.GET("/database/switch", h.getDatabaseSwitch)
		dbRoot := api.Group("", needRootTo("只有根账号能更换数据库地址"))
		dbRoot.POST("/database/test", h.testDatabase)
		dbRoot.POST("/database/switch", h.switchDatabase)
	}

	serveWeb(router, h.Web)
	return router
}

// errorJSON 统一的错误返回格式：{"error": "原因"}。
func errorJSON(c *gin.Context, status int, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": message})
}
