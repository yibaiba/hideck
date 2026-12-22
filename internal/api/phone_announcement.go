package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/mcpserver"
	"github.com/yibaiba/hideck/internal/phone"
)

const announcementInvalidCode = "phone_announcement_invalid"

const mcpAnnouncementSchema = `{"type":"object","required":["device_id","callee","filename","content_base64"],"properties":{` +
	`"device_id":{"type":"string","description":"来自 hideck_phone_devices 的电话设备 ID"},` +
	`"callee":{"type":"string","pattern":"^\\+?[0-9]{1,32}$"},` +
	`"filename":{"type":"string","description":"扩展名为 .wav、.amr、.amr-wb 或 .mp3 的音频文件名"},` +
	`"content_base64":{"type":"string","description":"base64 音频内容，不超过 16 MiB；播放超过 2 分钟的部分会被截断"},` +
	`"listen_seconds":{"type":"integer","minimum":0,"maximum":60,"description":"音频播放结束后保持通话的秒数；0 表示 5 秒"}` +
	`},"additionalProperties":false}`

// announcementInput is one announcement call request, decoded from either the
// REST multipart form or the MCP tool arguments.
type announcementInput struct {
	DeviceID    string
	Callee      string
	Extension   string
	Audio       []byte
	ListenAfter time.Duration
}

func (input announcementInput) validate() error {
	switch {
	case input.DeviceID == "" || input.Callee == "":
		return errors.New("device_id 和 callee 不能为空")
	case len(input.Audio) == 0:
		return errors.New("请提供音频内容")
	case len(input.Audio) > maxAutoAnswerAudioBytes:
		return errors.New("通知音频不能超过 16 MiB")
	case input.ListenAfter < 0 || input.ListenAfter > phone.MaxAnnouncementListenAfter:
		return errors.New("listen_seconds 必须在 0 到 60 之间")
	}
	if _, ok := autoAnswerAudioFormats[input.Extension]; !ok {
		return errors.New("通知音频支持 WAV、AMR、AMR-WB 或 MP3 文件")
	}
	return nil
}

// handlePhoneAnnouncement places a browserless call: it dials the callee, plays
// the uploaded audio once they answer, records the call and hangs up.
func (s *Server) handlePhoneAnnouncement(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAutoAnswerAudioBytes+(1<<20))
	file, err := c.FormFile("file")
	if err != nil {
		respondAnnouncementInvalid(c, errors.New("请选择不超过 16 MiB 的音频文件"))
		return
	}
	if c.Request.MultipartForm != nil {
		defer c.Request.MultipartForm.RemoveAll()
	}
	listenAfter, err := parseAnnouncementListenSeconds(c.PostForm("listen_seconds"))
	if err != nil {
		respondAnnouncementInvalid(c, err)
		return
	}
	source, err := file.Open()
	if err != nil {
		respondAnnouncementInvalid(c, errors.New("无法读取上传的音频文件"))
		return
	}
	audio, err := io.ReadAll(io.LimitReader(source, maxAutoAnswerAudioBytes+1))
	_ = source.Close()
	if err != nil {
		respondAnnouncementInvalid(c, errors.New("无法读取上传的音频文件"))
		return
	}
	s.useAnnouncementCall(c, announcementInput{
		DeviceID: strings.TrimSpace(c.Param("device_id")), Callee: strings.TrimSpace(c.PostForm("callee")),
		Extension: strings.ToLower(filepath.Ext(file.Filename)), Audio: audio, ListenAfter: listenAfter,
	})
}

func parseAnnouncementListenSeconds(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds < 0 || seconds > int(phone.MaxAnnouncementListenAfter/time.Second) {
		return 0, errors.New("listen_seconds 必须在 0 到 60 之间")
	}
	return time.Duration(seconds) * time.Second, nil
}

func respondAnnouncementInvalid(c businessContext, err error) {
	c.JSON(http.StatusBadRequest, gin.H{"status": "error", "code": announcementInvalidCode, "message": err.Error()})
}

// useAnnouncementCall is shared by REST and MCP. The device_id path parameter
// (or MCP argument) scopes the business mutation lock like other dial paths.
func (s *Server) useAnnouncementCall(c businessContext, input announcementInput) {
	if err := input.validate(); err != nil {
		respondAnnouncementInvalid(c, err)
		return
	}
	release, allowed := s.acquireBusinessMutation(c)
	if !allowed {
		return
	}
	defer release()
	if !s.requirePhone(c) {
		return
	}
	if s.pool != nil {
		if err := s.pool.PrepareCellularCall(businessRequestContext(c), input.DeviceID); err != nil {
			s.respondPhoneError(c, err)
			return
		}
	}
	audioPath, cleanup, err := s.stageAnnouncementAudio(input)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "code": announcementInvalidCode, "message": err.Error()})
		return
	}
	defer cleanup()
	view, err := s.phone.StartAnnouncementCall(phone.AnnouncementRequest{
		DeviceID: input.DeviceID, Callee: input.Callee, AudioPath: audioPath, ListenAfter: input.ListenAfter,
	})
	if err != nil {
		s.respondPhoneError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, view)
}

// stageAnnouncementAudio writes the upload next to the auto-answer audio and
// converts it to the prompt WAV. The returned cleanup removes both files; the
// call keeps its own decoded copy.
func (s *Server) stageAnnouncementAudio(input announcementInput) (string, func(), error) {
	directory := filepath.Dir(s.autoAnswerAudioPath())
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return "", nil, err
	}
	source, err := os.CreateTemp(directory, ".announcement-*"+input.Extension)
	if err != nil {
		return "", nil, err
	}
	sourcePath, convertedPath := source.Name(), source.Name()+".wav"
	cleanup := func() {
		_ = os.Remove(sourcePath)
		_ = os.Remove(convertedPath)
	}
	_, writeErr := source.Write(input.Audio)
	if err := errors.Join(writeErr, source.Close()); err != nil {
		cleanup()
		return "", nil, err
	}
	if err := s.phone.ConvertAnnouncementAudio(sourcePath, convertedPath); err != nil {
		cleanup()
		return "", nil, errors.New("音频格式转换失败：" + err.Error())
	}
	return convertedPath, cleanup, nil
}

func (s *Server) mcpAnnouncementTool() mcpserver.Tool {
	return mcpserver.Tool{
		Name: "hideck_phone_announce", Destructive: true,
		Description: "无需浏览器的通知电话：拨打被叫，接通后播放上传的音频并录音，在收听窗口结束后挂断。" +
			"60 秒未接通自动结束，沿用外呼限制。",
		Schema:  json.RawMessage(mcpAnnouncementSchema),
		Execute: s.mcpPhoneAnnounce,
	}
}

func decodeMCPAnnouncement(raw json.RawMessage) (announcementInput, error) {
	file, audio, err := mcpDecodeFile(raw)
	if err != nil {
		return announcementInput{}, err
	}
	var fields struct {
		Callee        string `json:"callee"`
		ListenSeconds int    `json:"listen_seconds"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return announcementInput{}, err
	}
	if fields.ListenSeconds < 0 || fields.ListenSeconds > int(phone.MaxAnnouncementListenAfter/time.Second) {
		return announcementInput{}, errors.New("listen_seconds 必须在 0 到 60 之间")
	}
	input := announcementInput{
		DeviceID: strings.TrimSpace(file.DeviceID), Callee: strings.TrimSpace(fields.Callee),
		Extension: strings.ToLower(filepath.Ext(file.Filename)), Audio: audio,
		ListenAfter: time.Duration(fields.ListenSeconds) * time.Second,
	}
	return input, input.validate()
}

func (s *Server) mcpPhoneAnnounce(ctx context.Context, raw json.RawMessage, progress mcpserver.Progress) (mcpserver.Result, error) {
	input, err := decodeMCPAnnouncement(raw)
	if err != nil {
		return mcpserver.Result{}, err
	}
	deviceArgument, err := json.Marshal(input.DeviceID)
	if err != nil {
		return mcpserver.Result{}, err
	}
	call := &businessCall{
		ctx: ctx, headers: make(http.Header), status: http.StatusOK, progress: progress,
		arguments: map[string]json.RawMessage{"device_id": deviceArgument},
	}
	s.useAnnouncementCall(call, input)
	return mcpBusinessResult(call)
}
