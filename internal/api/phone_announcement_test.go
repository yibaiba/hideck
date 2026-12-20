package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestDecodeMCPAnnouncementAcceptsAudioAndListenWindow(t *testing.T) {
	raw := json.RawMessage(`{"device_id":"dev-1","callee":"01000000000","filename":"notice.mp3","content_base64":"` +
		base64.StdEncoding.EncodeToString([]byte("audio")) + `","listen_seconds":12}`)
	input, err := decodeMCPAnnouncement(raw)
	if err != nil {
		t.Fatal(err)
	}
	if input.DeviceID != "dev-1" || input.Callee != "01000000000" || input.Extension != ".mp3" ||
		string(input.Audio) != "audio" || input.ListenAfter != 12*time.Second {
		t.Fatalf("decoded announcement = %+v", input)
	}
}

func TestDecodeMCPAnnouncementRejectsInvalidInput(t *testing.T) {
	audio := base64.StdEncoding.EncodeToString([]byte("audio"))
	cases := map[string]string{
		"missing device":   `{"callee":"010","filename":"a.wav","content_base64":"` + audio + `"}`,
		"missing callee":   `{"device_id":"dev-1","filename":"a.wav","content_base64":"` + audio + `"}`,
		"host path":        `{"device_id":"dev-1","callee":"010","filename":"../a.wav","content_base64":"` + audio + `"}`,
		"unsupported type": `{"device_id":"dev-1","callee":"010","filename":"a.txt","content_base64":"` + audio + `"}`,
		"empty audio":      `{"device_id":"dev-1","callee":"010","filename":"a.wav","content_base64":""}`,
		"listen too long":  `{"device_id":"dev-1","callee":"010","filename":"a.wav","content_base64":"` + audio + `","listen_seconds":61}`,
		"negative listen":  `{"device_id":"dev-1","callee":"010","filename":"a.wav","content_base64":"` + audio + `","listen_seconds":-1}`,
		"invalid base64":   `{"device_id":"dev-1","callee":"010","filename":"a.wav","content_base64":"%%%"}`,
	}
	for name, raw := range cases {
		if _, err := decodeMCPAnnouncement(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func announcementRequest(t *testing.T, fields map[string]string, filename string, audio []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if filename != "" {
		part, err := form.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(audio); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	server := &Server{}
	router.POST("/api/phone/devices/:device_id/announcements", server.handlePhoneAnnouncement)
	request := httptest.NewRequest(http.MethodPost, "/api/phone/devices/dev-1/announcements", &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestPhoneAnnouncementRESTRejectsInvalidUploads(t *testing.T) {
	cases := map[string]struct {
		fields   map[string]string
		filename string
		audio    []byte
	}{
		"missing file":     {fields: map[string]string{"callee": "010"}},
		"missing callee":   {fields: map[string]string{}, filename: "a.wav", audio: []byte("audio")},
		"unsupported type": {fields: map[string]string{"callee": "010"}, filename: "a.txt", audio: []byte("audio")},
		"empty audio":      {fields: map[string]string{"callee": "010"}, filename: "a.wav"},
		"listen too long":  {fields: map[string]string{"callee": "010", "listen_seconds": "61"}, filename: "a.wav", audio: []byte("audio")},
		"listen not int":   {fields: map[string]string{"callee": "010", "listen_seconds": "five"}, filename: "a.wav", audio: []byte("audio")},
		"listen overflow":  {fields: map[string]string{"callee": "010", "listen_seconds": "9223372036854775807"}, filename: "a.wav", audio: []byte("audio")},
	}
	for name, test := range cases {
		recorder := announcementRequest(t, test.fields, test.filename, test.audio)
		var payload map[string]string
		_ = json.Unmarshal(recorder.Body.Bytes(), &payload)
		if recorder.Code != http.StatusBadRequest || payload["code"] != announcementInvalidCode {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestPhoneAnnouncementRESTValidRequestReachesPhoneService(t *testing.T) {
	recorder := announcementRequest(t, map[string]string{"callee": "+8210", "listen_seconds": "3"}, "notice.MP3", []byte("audio"))
	var payload map[string]string
	_ = json.Unmarshal(recorder.Body.Bytes(), &payload)
	// The server under test has no phone service, so a valid upload stops at the phone check.
	if recorder.Code != http.StatusServiceUnavailable || payload["code"] != "phone_unavailable" {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
