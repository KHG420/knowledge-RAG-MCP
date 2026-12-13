package manage

import (
	"knowledge-mcp/internal/knowledge"
	"path/filepath"
	"testing"
	"time"
)

func TestQualityRequiresApplicableCase(t *testing.T) {
	sample := qualitySet[0]
	doc := knowledge.DocumentInfo{ID: "claim-reply-request-evidence-example", OriginalName: "claim-reply-request-evidence.md", Version: "v1"}
	body := "# 航段结束\n**当轮来信** x\n**当时已发** y\n**可借鉴的处理** z\nReply EN: Please verify.\nReply ZH: 请核对。"
	var r qualityResult
	checkCase(sample, &r, doc, "a", "# 停航\n"+body, false)
	if !r.Covered || r.Relevant {
		t.Fatal(r)
	}
	checkCase(sample, &r, doc, "a", body, true)
	if !r.Relevant || r.Applicable {
		t.Fatal(r)
	}
	checkCase(sample, &r, doc, "a", body, false)
	if !r.Applicable || r.Citation != "claim-replies/"+doc.ID+"@v1#a" {
		t.Fatal(r)
	}
	var neg qualityResult
	checkCase(qualitySet[len(qualitySet)-2], &neg, doc, "a", body, false)
	if neg.Relevant {
		t.Fatal("wrong action treated as an answer")
	}
}
func TestLatestEvaluationAndFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1", "eosp.json")
	if r, err := readQuality(path); err != nil || r != nil {
		t.Fatal(r, err)
	}
	for _, failed := range []bool{false, true} {
		if err := saveQuality(path, qualityResult{At: time.Now(), Failed: failed, Relevant: !failed}); err != nil {
			t.Fatal(err)
		}
		if r, err := readQuality(path); err != nil || r.Failed != failed || r.Relevant == failed {
			t.Fatal(r, err)
		}
	}
}
