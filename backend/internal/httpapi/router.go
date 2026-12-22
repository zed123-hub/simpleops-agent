// Package httpapi 是 HTTP 接口层（基于 Gin）。
//
// 这一层只做三件事：
//  1. 校验请求参数，转换成业务参数；
//  2. 调用业务服务（chat、incident、inventory 等）；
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
	"github.com/zed123-hub/simpleops-agent/internal/chatvision"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/credstore"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/devwork"
	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
	"github.com/zed123-hub/simpleops-agent/internal/llm"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
	"github.com/zed123-hub/simpleops-agent/internal/runsettings"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/task"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// Handlers 汇总接口层需要的业务服务。
type Handlers struct {
	Chat *chat.Service
	// Platform 是 Agent 连接自家知识库平台（为 nil 时不提供“设定 › 知识库”和来源预览转发）。
	Platform *knowledge.Platform
	// ChatVision 是聊天图片理解模型（设定 › 模型；为 nil 时不提供）。
	ChatVision  *chatvision.Service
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
	// UserMemory 是个人记忆（我的记忆页、纠正、撤销；为 nil 时不提供），MemoryConsolidator 是“立即整理”用的整理员。
	UserMemory         *usermemory.Service
	MemoryConsolidator *usermemory.Consolidator
	Web                fs.FS // 网页文件（编进程序的，或开发时的 frontend/dist），为 nil 表示不提供网页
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
	// limitBody：请求体默认最多 1MB、1 分钟内传完，上传附件等单独放宽（limits.go）
	router.Use(gin.Recovery(), requestLogger(), limitBody())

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
		admin.POST("/hosts/probe", h.probeHost)                          // 服务器测试连接：先拿指纹核对，再用只读账号跑查看命令
		admin.POST("/middlewares/probe", h.probeMiddleware)              // Prometheus 测试连接
		admin.POST("/middlewares/link-preview", h.previewMiddlewareLink) // Prometheus、日志来源“试打开链接”（只拼地址）
		admin.POST("/credentials/keypair", h.createKeypair)              // Agent 生成 SSH 钥匙，只返回公钥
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
		admin.PUT("/model/profiles/:id/query", h.setQueryModel)
		admin.DELETE("/model/query", h.clearQueryModel)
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
		// 回答途中还能说话（多 Agent 和人机协作，collab_handler.go）
		api.POST("/conversations/:id/turn/interject", h.interject)    // 插话：补充、改口、“先不查这个”
		api.POST("/conversations/:id/turn/cards/:card", h.answerCard) // 回答询问卡片（点选项或打字）
		api.POST("/conversations/:id/agents/tell", h.tellAgent)       // 点进子 Agent 直接对它说话（必要时重启它）
		api.GET("/conversations/:id/agents", h.listAgents)            // 会话的子 Agent 名册（右侧“协作”面板）
		api.PUT("/conversations/:id/agents/pin", h.pinAgent)          // 置顶、取消置顶一个子 Agent
		api.GET("/conversations/:id/messages/:mid/trace", h.getTrace) // 一条答复的运行记录（右侧“协作”面板）
		api.POST("/attachments", h.uploadAttachment)                  // 聊天附件（先传好，提问时带上编号）
		api.GET("/attachments/:id", h.getAttachment)
		api.GET("/attachments/:id/file", h.getAttachmentFile)
		api.GET("/attachments/:id/sheet", h.getAttachmentSheet)
		api.GET("/attachments/:id/diagram", h.getAttachmentDiagram)
		api.DELETE("/attachments/:id", h.deleteAttachment)
		api.GET("/folders", h.listFolders)
		api.POST("/folders", h.createFolder)
		api.PATCH("/folders/:id", h.renameFolder)
		api.DELETE("/folders/:id", h.deleteFolder)

		// 个人记忆：每个人只能看、改自己的，严格互不可见；管理员只看谁有几条、按环境开关（memory_handler.go）
		if h.UserMemory != nil {
			h.registerMemoryRoutes(api, admin)
		}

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

		// 通知渠道（管理员，全局）和按环境的通知规则（看：所有人；改：管理员）；任务勾选的通知方式存在任务上
		api.GET("/notify/kinds", h.notifyKinds)
		admin.GET("/notify/options", h.getNotifyOptions)
		admin.PUT("/notify/options", h.saveNotifyOptions)
		admin.GET("/notify/channels", h.listNotifyChannels)
		admin.POST("/notify/channels", h.createNotifyChannel)
		admin.POST("/notify/channels/test", h.testNotifyChannel)
		admin.PUT("/notify/channels/:id", h.updateNotifyChannel)
		admin.PATCH("/notify/channels/:id", h.switchNotifyChannel)
		admin.DELETE("/notify/channels/:id", h.deleteNotifyChannel)
		api.GET("/notify/rules", h.listNotifyRules)
		admin.PUT("/notify/rules", h.saveNotifyRules)
		api.GET("/notify/choices", h.listNotifyChoices) // 任务的通知方式用的渠道名字和种类（不含地址和密码）

		// 网页提醒（铃铛）：每个登录的人看给所有人的和只给他自己的，已读状态各管各的（inbox_handler.go）
		api.GET("/inbox", h.listInbox)
		api.GET("/inbox/status", h.inboxStatus)
		api.POST("/inbox/read", h.markInboxRead)

		// 知识库：Agent 不自带知识库。接自家知识库（另一个程序）的设置在“设定 › 知识库”；来源预览、开发助手选范本时
		// 读文档的只读请求由 Agent 带着接口令牌转给知识库平台（knowledge_platform.go），浏览器不用另外登录知识库平台。
		api.GET("/knowledge/platform", h.getKnowledgeLink)   // 侧栏“知识库”跳到哪（接了自家知识库才有）
		api.GET("/knowledge/binding", h.getKnowledgeBinding) // 侧栏“知识库”页：每个环境查知识库平台的哪个环境库
		admin.PUT("/knowledge/binding/library", h.setKnowledgeLibrary)
		admin.GET("/settings/knowledge", h.getKnowledgeSettings)
		admin.POST("/settings/knowledge/test", h.testKnowledgeSettings)
		admin.PUT("/settings/knowledge", h.saveKnowledgeSettings)
		h.registerKnowledgeForward(api)

		// 聊天图片理解模型（设定 › 模型）：查看谁都可以（聊天框据此决定收不收图片），修改要管理员
		api.GET("/settings/vision", h.getChatVision)
		admin.POST("/settings/vision/test", h.testChatVision)
		admin.PUT("/settings/vision", h.saveChatVision)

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
