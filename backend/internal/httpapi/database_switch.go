package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
)

// 更换数据库地址（设计见 docs/design/12 2.11 节）：Agent 和知识库平台各换各的库，接口一样。
//   GET  /database/switch  管理员：存储位置、上一个地址、最近一次结果、切换进度
//   POST /database/test    根账号：用临时连接测试新地址（或上一个地址），只读
//   POST /database/switch  根账号：再测一次 → 核对手输的库名和根账号密码 → 开始切换（等正在进行的工作，最多 1 分钟，然后重启）

// switchRequest 是测试和切换的请求。Use 为 "previous" 时用上一个地址，不用填地址。
type switchRequest struct {
	Use string `json:"use"`
	dbswitch.Input
	RootPassword    string `json:"root_password"`
	ConfirmDatabase string `json:"confirm_database"`
}

func (h *Handlers) dbSwitchReady(c *gin.Context) bool {
	if h.DBSwitch == nil {
		errorJSON(c, http.StatusNotFound, "这个服务没有提供更换数据库地址")
		return false
	}
	return true
}

// getDatabaseSwitch GET /database/switch：页面切换时每秒查一次进度。
func (h *Handlers) getDatabaseSwitch(c *gin.Context) {
	if !h.dbSwitchReady(c) {
		return
	}
	c.JSON(http.StatusOK, h.DBSwitch.Location())
}

// testDatabase POST /database/test：测试新地址，返回能不能换、新库里有什么、换过去会怎样。
func (h *Handlers) testDatabase(c *gin.Context) {
	if !h.dbSwitchReady(c) {
		return
	}
	var req switchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	conn, _, err := h.DBSwitch.Candidate(req.Use, req.Input)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.Set(ctxAudited, true) // 测试不改动任何东西，不记操作日志
	c.JSON(http.StatusOK, h.DBSwitch.Test(c.Request.Context(), conn))
}

// switchDatabase POST /database/switch：开始切换。
func (h *Handlers) switchDatabase(c *gin.Context) {
	if !h.dbSwitchReady(c) || !h.accessReady(c) {
		return
	}
	var req switchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	ctx := c.Request.Context()
	conn, to, err := h.DBSwitch.Candidate(req.Use, req.Input)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	// 页面上测过也不算数：这里再测一次（中间可能隔了很久，库也可能变了）。
	probe := h.DBSwitch.Test(ctx, conn)
	if !probe.OK {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "新地址没通过测试，没有切换", "probe": probe})
		return
	}
	if strings.TrimSpace(req.ConfirmDatabase) != probe.Database {
		errorJSON(c, http.StatusBadRequest, fmt.Sprintf("库名对不上：请手动输入新库的库名 %s 确认", probe.Database))
		return
	}
	if err := h.Access.VerifyRootPassword(ctx, req.RootPassword); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, access.ErrWrongRootPassword) {
			status = http.StatusForbidden
		}
		errorJSON(c, status, err.Error())
		return
	}
	if msg := h.rootStillDefault(c); msg != "" {
		errorJSON(c, http.StatusConflict, msg)
		return
	}
	kind := dbswitch.KindSwitch
	if req.Use == "previous" {
		kind = dbswitch.KindBack
	}
	from := h.DBSwitch.Addr.Target
	if err := h.DBSwitch.Begin(kind, conn, to, actorOf(c), c.ClientIP()); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, dbswitch.ErrBusy) {
			status = http.StatusConflict
		}
		errorJSON(c, status, err.Error())
		return
	}
	h.audit(c, "database.switch.start", "database", probe.Target,
		fmt.Sprintf("开始更换数据库地址：%s → %s（服务随后重启）", from, probe.Target),
		map[string]any{"kind": kind, "from": from, "to": probe.Target, "contents": probe.Contents.Kind})
	c.JSON(http.StatusAccepted, h.DBSwitch.Location())
}

// rootStillDefault：根账号还是初始密码 SimpleOps 时不让换库——谁都知道初始密码，换库等于能把以后的数据（对话、交给 Agent 的凭据）
// 引到别人的库里。
func (h *Handlers) rootStillDefault(c *gin.Context) string {
	isDefault, err := h.Access.RootUsesDefaultPassword(c.Request.Context())
	if err != nil || !isDefault {
		return ""
	}
	return "根账号还是初始密码 SimpleOps，先改掉密码再换库（右上角头像 › 修改密码）"
}
