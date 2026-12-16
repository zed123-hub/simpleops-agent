package httpapi

import (
	"errors"
	"io/fs"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/dbsetup"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
)

// NewSetupRouter 是“还没接数据库”时的全部接口（Agent 和知识库平台共用）：程序装好就能启动，
// 管理员用默认管理员登录网页，第一页填数据库地址、测试连接、保存；保存后程序原地重启，进入正常使用。
//
// 这时只有这几个接口，其它 /api/ 一律 404，网页照常提供（前端先问 GET /api/v1/setup，
// 回答 setup=true 就显示“连接数据库”页面）：
//   - GET  /healthz             {"status":"ok","product":…,"setup":true}（安装脚本、监控照常探测）
//   - GET  /api/v1/setup        不用登录：程序名、版本、要建的库名、要不要 pgvector
//   - POST /api/v1/auth/login   只认默认管理员（账号表还不存在），试错太多锁 5 分钟
//   - POST /api/v1/setup/test   测试连接（不保存）
//   - POST /api/v1/setup/save   再测一遍，能用就保存并重启
func NewSetupRouter(svc *dbsetup.Service, web fs.FS, trustedProxies []string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	if err := router.SetTrustedProxies(trustedProxies); err != nil {
		log.Printf("警告：server.trusted_proxies 写法不对（%v），不认任何 X-Forwarded-For", err)
		router.SetTrustedProxies(nil)
	}
	router.Use(gin.Recovery(), requestLogger())

	router.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "product": svc.Product, "setup": true})
	})
	router.GET("/api/v1/setup", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"setup": true, "product": svc.Product, "name": svc.Name, "version": svc.Version,
			"database": svc.Database, "need_vector": svc.NeedVector,
		})
	})
	router.POST("/api/v1/auth/login", func(c *gin.Context) {
		var req loginRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			errorJSON(c, http.StatusBadRequest, "请求格式不对")
			return
		}
		token, err := svc.Login(req.Username, req.Password, c.ClientIP())
		switch {
		case errors.Is(err, dbsetup.ErrLocked):
			errorJSON(c, http.StatusTooManyRequests, err.Error())
			return
		case errors.Is(err, dbsetup.ErrBadLogin):
			log.Printf("接数据库页面登录失败：来源 %s", c.ClientIP())
			errorJSON(c, http.StatusUnauthorized, err.Error())
			return
		case err != nil:
			errorJSON(c, http.StatusInternalServerError, "登录失败："+err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{"token": token, "setup": true})
	})

	authed := router.Group("/api/v1/setup", func(c *gin.Context) {
		if !svc.Authorized(strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")) {
			errorJSON(c, http.StatusUnauthorized, "请先用默认管理员登录")
			return
		}
		c.Next()
	})
	authed.POST("/test", func(c *gin.Context) {
		conn, ok := setupConn(c, svc)
		if !ok {
			return
		}
		c.JSON(http.StatusOK, svc.Test(c.Request.Context(), conn))
	})
	authed.POST("/save", func(c *gin.Context) {
		conn, ok := setupConn(c, svc)
		if !ok {
			return
		}
		res, err := svc.Save(c.Request.Context(), conn)
		if err != nil {
			errorJSON(c, http.StatusConflict, dbswitch.Scrub(err.Error(), conn))
			return
		}
		if !res.OK {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "没通过测试，没有保存", "probe": res})
			return
		}
		log.Printf("接数据库：已保存 %s（账号 %s），程序马上重启", res.Target, res.User)
		c.JSON(http.StatusOK, gin.H{"saved": true, "probe": res})
	})

	serveWeb(router, web)
	return router
}

// setupConn 读页面上填的地址，拼成连接串。
func setupConn(c *gin.Context, svc *dbsetup.Service) (string, bool) {
	var in dbswitch.Input
	if err := c.ShouldBindJSON(&in); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return "", false
	}
	conn, err := svc.ConnString(in)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return "", false
	}
	return conn, true
}
