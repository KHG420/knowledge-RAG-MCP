package manage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnlySanitizedFeedbackBecomesACase(t *testing.T) {
	root := t.TempDir()
	key := strings.Repeat("a", 64)
	path := filepath.Join(root, key+".json")
	const good = `{"revision":1,"feedback":{"subject":"航段结束","action":"request_evidence","english":"Please supply the records before the end of sea passage.","chinese":"请提供航段结束前的记录。","sanitized":true,"usage":"used","draft":"edited","outcome":"unknown"}}`
	for _, text := range []string{strings.Replace(good, "true", "false", 1), strings.Replace(good, "records", "records V001", 1), strings.Replace(good, "unknown", "ignored", 1), good + good} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readFeedback(root, key); err == nil {
			t.Fatal("unsafe feedback accepted")
		}
	}
	if err := os.WriteFile(path, []byte(good), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFeedback(root, "../"+key); err == nil {
		t.Fatal("outside directory")
	}
	entry, err := readFeedback(root, key)
	if err != nil {
		t.Fatal(err)
	}
	if entry.name() != "claim-reply-request-evidence" {
		t.Fatal(entry.name())
	}
	for _, marker := range []string{"# 航段结束", "**当轮来信**", "**当时已发**", "**可借鉴的处理**", "Reply EN: ", "Reply ZH: "} {
		if !strings.Contains(entry.markdown(), marker) {
			t.Fatal(marker)
		}
	}
	if strings.Contains(entry.markdown(), key) {
		t.Fatal("feedback key in prose")
	}
}

func TestNewSubjectAndAdminReview(t *testing.T) {
	var e feedbackEntry
	e.Feedback.Subject = "轴功率数据"
	if err := e.confirmSubject(strings.NewReader("")); err != nil || e.Feedback.Subject != "轴功率数据" {
		t.Fatal("legacy submission changed")
	}
	for _, bad := range []string{`{"subject":"船"}`, `{"subject":"编号A23"}`, `{"subject":"客户@地址"}`, `{"subject":"测试主题","action":"relay"}`, `{"subject":"测试主题"}{}`, strings.Repeat(" ", 257)} {
		if e.confirmSubject(strings.NewReader(bad)) == nil || e.Feedback.Subject != "轴功率数据" {
			t.Fatal("unsafe override")
		}
	}
	if e.confirmSubject(strings.NewReader(`{"subject":"轴功率核验"}`)) != nil || !strings.HasPrefix(e.markdown(), "# 轴功率核验 · 已发复盘") {
		t.Fatal("new topic missing")
	}
}
