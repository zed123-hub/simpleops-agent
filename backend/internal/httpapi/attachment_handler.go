package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/fileview"
)

// 聊天附件接口（见 docs/design/15）。所有登录的人都能用，权限跟着会话走（chat/attachments.go）：
// 还没发出去的附件只有上传的人能看、能删；发出去的，能看这个会话的人都能看。
//
//	POST   /attachments              上传一个附件（multipart：file、conversation_id 可选、pasted、sensitive）
//	GET    /attachments/:id          附件信息和解析出的文字（文字版、代码视图用）
//	GET    /attachments/:id/file     原件（?download=1 下载）
//	GET    /attachments/:id/sheet    Excel 附件的一屏
//	GET    /attachments/:id/diagram  draw.io / Visio 附件一页的简图
//	DELETE /attachments/:id          删掉还没发出去的附件

// attachmentError 把附件的错误转成 HTTP 状态码：不支持的类型（图片、旧版 Office、扩展名和内容不符……）是 415，
// 其余（解析失败、会话不对）按对话的规则处理；原因原样给页面。
func attachmentError(c *gin.Context, err error) {
	var mismatch *docparse.MismatchError
	switch {
	case errors.Is(err, chat.ErrAttachmentNotFound):
		errorJSON(c, http.StatusNotFound, err.Error())
	case errors.As(err, &mismatch), errors.Is(err, docparse.ErrImage), errors.Is(err, chat.ErrAttachmentImage), errors.Is(err, docparse.ErrVideo),
		errors.Is(err, docparse.ErrBinary), errors.Is(err, docparse.ErrLegacyOffice):
		errorJSON(c, http.StatusUnsupportedMediaType, err.Error())
	default:
		chatError(c, err)
	}
}

// uploadAttachment POST /attachments
func (h *Handlers) uploadAttachment(c *gin.Context) {
	fh, err := c.FormFile("file")
	clearReadDeadline(c) // 表单读完了，后面解析文件多久都不受上传时限影响（limits.go）
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		errorJSON(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("文件超过 %dMB", chat.MaxAttachmentBytes>>20))
		return
	}
	if err != nil {
		errorJSON(c, http.StatusBadRequest, "请选择要上传的文件")
		return
	}
	if fh.Size > chat.MaxAttachmentBytes {
		errorJSON(c, http.StatusBadRequest, fmt.Sprintf("%s 超过 %dMB", fh.Filename, chat.MaxAttachmentBytes>>20))
		return
	}
	var convID *uint
	if raw := c.PostForm("conversation_id"); raw != "" && raw != "0" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n == 0 {
			errorJSON(c, http.StatusBadRequest, "会话编号不对")
			return
		}
		id := uint(n)
		convID = &id
	}
	opened, err := fh.Open()
	if err != nil {
		errorJSON(c, http.StatusBadRequest, "读取上传的文件失败")
		return
	}
	defer opened.Close()
	att, err := h.Chat.UploadAttachment(c.Request.Context(), chatActor(c), chat.AttachmentInput{
		ConversationID: convID, Name: fh.Filename,
		File:      fileview.UploadedFile{Name: fh.Filename, Source: opened, Size: fh.Size},
		Pasted:    c.PostForm("pasted") == "1" || c.PostForm("pasted") == "true",
		Sensitive: c.PostForm("sensitive"),
	})
	if err != nil {
		attachmentError(c, err)
		return
	}
	c.JSON(http.StatusCreated, att)
}

// getAttachment GET /attachments/:id
func (h *Handlers) getAttachment(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	att, err := h.Chat.GetAttachment(c.Request.Context(), chatActor(c), id)
	if err != nil {
		attachmentError(c, err)
		return
	}
	c.JSON(http.StatusOK, att)
}

// getAttachmentFile GET /attachments/:id/file
func (h *Handlers) getAttachmentFile(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	att, files, err := h.Chat.AttachmentFile(c.Request.Context(), chatActor(c), id)
	if err != nil {
		attachmentError(c, err)
		return
	}
	info, err := files.Info(c.Request.Context(), att.FileSHA256)
	if err != nil {
		errorJSON(c, http.StatusNotFound, "附件原件不存在")
		return
	}
	serveStoredFile(c, storedFile{Name: att.Name, SHA256: info.SHA256, Kind: info.Kind, MIME: info.MIME, Size: info.Size,
		Download: c.Query("download") == "1"},
		func(w io.Writer) error {
			_, err := files.WriteTo(c.Request.Context(), att.FileSHA256, w)
			return err
		})
}

// getAttachmentSheet GET /attachments/:id/sheet?sheet=&first=&limit=
func (h *Handlers) getAttachmentSheet(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	sheet, first, limit := sheetParams(c)
	view, err := h.Chat.AttachmentSheet(c.Request.Context(), chatActor(c), id, sheet, first, limit)
	if err != nil {
		attachmentError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// getAttachmentDiagram GET /attachments/:id/diagram?page=
func (h *Handlers) getAttachmentDiagram(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.Query("page"))
	view, err := h.Chat.AttachmentDiagram(c.Request.Context(), chatActor(c), id, page)
	if err != nil {
		attachmentError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// deleteAttachment DELETE /attachments/:id
func (h *Handlers) deleteAttachment(c *gin.Context) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	if err := h.Chat.DeleteAttachment(c.Request.Context(), chatActor(c), id); err != nil {
		attachmentError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
