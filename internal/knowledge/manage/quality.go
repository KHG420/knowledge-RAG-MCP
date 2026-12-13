package manage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"knowledge-mcp/internal/knowledge"
)

// Each positive prompt is a paraphrased dispute with a known response action.
// No source messages, ship names or live contract details enter this set.
type qualityCase struct {
	ID                    string `json:"id"`
	Question              string `json:"question"`
	Expected              string `json:"expected"`
	Negative              bool   `json:"negative"`
	action, query, anchor string
}

var qualitySet = []qualityCase{
	{"eosp", "航段结束前后的燃油怎么拆分？", "索取分界记录", false, "request-evidence", "航段结束 EOSP", "航段结束"},
	{"stoppage", "两份记录中的停航结束时刻不同，如何复算？", "对齐停航时点", false, "recalculate", "停航 stoppage", "停航"},
	{"current", "客户询问指定报告是否列出了海流数据", "核对报告栏目", false, "check-report", "海流资料 current records", "海流资料"},
	{"weather", "两家气象机构的结论不同，如何解释？", "对齐时空点", false, "explain", "气象报告 weather reports", "气象报告"},
	{"hull", "租家指称船底污损，船东该如何转述？", "核对转述范围", false, "relay", "污底 hull fouling", "污底"},
	{"savings", "同时质疑报告时限和节油抵扣，应先核实什么？", "复核合同解释", false, "review-position", "节油抵扣 fuel savings", "节油抵扣"},
	{"grid-current", "网格海流和船位实测为什么有差异？", "解释网格和点位观测的区别", false, "explain", "海流 网格 观测 数据精度 gridded ocean currents measured on board", "海流网格"},
	{"compare-periods", "修订时能否给出纳入及剔除该时段的两组结果？", "分列复算情形", false, "recalculate", "纳入 剔除 两种情形 结果对比 include exclude comparison", "纳入和剔除"},
	{"speed-source", "报告航速采用船长午报还是 AIS？", "核对航速来源", false, "check-report", "航速数据 来源 午报 AIS speed source noon report", "报告航速"},
	{"safe-speed", "为安全减速需提供哪些记录？", "核对通报和日志", false, "request-evidence", "安全减速 通报 航行记录 speed reduction for safety logbook", "安全减速"},
	{"award-source", "对方援引裁决摘要，如何核实？", "索取裁决出处", false, "request-evidence", "仲裁裁决 摘要 具体出处 arbitration award citation", "裁决摘要"},
	{"demurrage", "如何确定滞期费的支付期限？", "无对应案例", true, "explain", "滞期费 demurrage", "滞期费"},
	{"insurance", "船壳保险免赔额如何复算？", "无对应案例", true, "recalculate", "船壳保险 hull insurance", "船壳保险"},
}
var qualityActions = map[string]string{
	"request-evidence": "补证 船报 fuel records documentary evidence",
	"recalculate":      "区间 复算 revised report alternative period result",
	"check-report":     "报告版本 原文 观测 issued report confirm facts",
	"explain":          "技术说明 分段 核算 calculation method explain",
	"relay":            "客户 转述 租家 船东 customer forwarding proposed reply",
	"review-position":  "合同 反复异议 reviewed position CP interpretation",
}

type qualityResult struct {
	At         time.Time `json:"at"`
	Failed     bool      `json:"failed"`
	Covered    bool      `json:"covered"`
	Relevant   bool      `json:"relevant"`
	Applicable bool      `json:"applicable"`
	Citation   string    `json:"citation,omitempty"`
}

var qualityLock sync.Mutex

func checkCase(c qualityCase, result *qualityResult, doc knowledge.DocumentInfo, chunk, body string, truncated bool) {
	prefix := "claim-reply-" + c.action
	if doc.OriginalName != prefix+".md" || !strings.HasPrefix(doc.ID, prefix+"-") || !strings.Contains(body, "**当轮来信**") {
		return
	}
	result.Covered = true
	title, _, _ := strings.Cut(body, "\n")
	if !strings.Contains(title, c.anchor) {
		return
	}
	result.Relevant = true
	if truncated || len(body) > 4096 || !strings.Contains(body, "**当时已发**") || !strings.Contains(body, "**可借鉴的处理**") {
		return
	}
	for _, prefix := range []string{"Reply EN: ", "Reply ZH: "} {
		ok := false
		for _, line := range strings.Split(body, "\n") {
			if suffix, found := strings.CutPrefix(line, prefix); found && strings.TrimSpace(suffix) != "" {
				ok = true
				break
			}
		}
		if !ok {
			return
		}
	}
	result.Applicable = true
	if doc.Version != "" && chunk != "" {
		result.Citation = knowledge.PassageCitation(knowledge.ClaimLibrary, doc.ID, doc.Version, chunk)
	}
}

func evaluate(ctx context.Context, s *knowledge.Store, c qualityCase) (qualityResult, error) {
	res := qualityResult{At: time.Now().UTC()}
	terms := qualityActions[c.action]
	if terms > c.query {
		terms = c.query + " / " + terms
	} else {
		terms += " / " + c.query
	}
	hits, err := s.HybridSearchContext(ctx, terms, 20, knowledge.SearchFilter{})
	if err != nil {
		return res, err
	}
	budget := 20000
	for i, h := range hits {
		if budget <= 0 || i >= 20 {
			break
		}
		if h.KBName != "" && h.KBName != knowledge.ClaimLibrary {
			continue
		}
		doc, body, cut, err := s.ResearchPassage(ctx, h.Document.ID, h.Location.ChunkID, budget)
		if errors.Is(err, knowledge.ErrNotReleased) || errors.Is(err, knowledge.ErrPassageUnavailable) {
			continue
		}
		if err != nil {
			return res, err
		}
		budget -= utf8.RuneCountInString(body)
		checkCase(c, &res, doc, h.Location.ChunkID, body, cut)
		if res.Citation != "" {
			break
		}
	}
	return res, ctx.Err()
}

// Keep one atomic result per fixed question. Neither traffic nor uploaded data
// can create additional result files.
func saveQuality(path string, result qualityResult) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".result-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(result)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func readQuality(path string) (*qualityResult, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r qualityResult
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(b) > 4096 || json.Unmarshal(b, &r) != nil || r.At.IsZero() {
		return nil, errors.New("invalid quality result")
	}
	return &r, nil
}

func (srv *Server) handleQuality(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("kb") != knowledge.ClaimLibrary {
		writeError(w, 400, "invalid library")
		return
	}
	root := filepath.Join(srv.Service().DataDir(), ".claim-quality", "v1")
	rows := make([]any, 0, len(qualitySet))
	for _, c := range qualitySet {
		path := filepath.Join(root, c.ID+".json")
		if r.Method == http.MethodPost {
			if c.ID != r.PathValue("id") {
				continue
			}
			if !qualityLock.TryLock() {
				writeError(w, 429, "busy")
				return
			}
			defer qualityLock.Unlock()
			ctx, cancel := context.WithTimeout(r.Context(), 16*time.Second)
			defer cancel()
			res, err := evaluate(ctx, srv.Service().WithKB(knowledge.ClaimLibrary), c)
			if r.Context().Err() != nil {
				return
			}
			if err != nil {
				res = qualityResult{At: time.Now().UTC(), Failed: true}
			}
			if saveQuality(path, res) != nil {
				writeError(w, 503, "cannot save result")
				return
			}
			writeJSON(w, 200, res)
			return
		}
		result, err := readQuality(path)
		if err != nil {
			writeError(w, 503, "cannot read results")
			return
		}
		rows = append(rows, map[string]any{"sample": c, "result": result})
	}
	if r.Method == http.MethodPost {
		writeError(w, 404, "unknown sample")
		return
	}
	writeJSON(w, 200, map[string]any{"rows": rows})
}
