package convo

import (
	"encoding/json"
	"strings"
	"testing"
)

func askTabWrapThreeInput(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"questions": []map[string]any{
			{
				"header":      "目标环境",
				"question":    "本次演练先在哪个环境执行？",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "开发集群", "description": "先在开发环境验证流程"},
					{"label": "预发集群", "description": "在预发环境做全量演练"},
					{"label": "本地沙箱", "description": "仅在本机容器内验证"},
				},
			},
			{
				"header":      "发布窗口",
				"question":    "演练需要覆盖哪些时段？（可多选）",
				"multiSelect": true,
				"options": []map[string]any{
					{"label": "工作日白天", "description": "研发与值班均在线"},
					{"label": "工作日夜间", "description": "低峰期流量较小"},
					{"label": "周末上午", "description": "变更窗口更充裕"},
				},
			},
			{
				"header":      "回滚方式",
				"question":    "异常时采用哪种回滚方式？",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "自动回退", "description": "探针失败立即切回上一版本"},
					{"label": "手动确认", "description": "暂停发布并等待人工处理"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func askTabWrapFourInput(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"questions": []map[string]any{
			{
				"header":      "部署区域",
				"question":    "本次同步先开放哪一个区域？它会决定首批镜像仓库和配置中心的切换顺序。",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "华北机房", "description": "优先切换核心节点并观察一小时"},
					{"label": "华东机房", "description": "与备用链路一起灰度验证"},
					{"label": "全区同步", "description": "所有区域按同一批次推进"},
				},
			},
			{
				"header":      "日志级别",
				"question":    "切换期间服务端采用什么日志级别？这会影响磁盘占用和排障速度。",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "保持 info", "description": "只记录关键状态变更"},
					{"label": "临时 debug", "description": "输出完整请求链路便于核查"},
				},
			},
			{
				"header":      "通知渠道",
				"question":    "状态变更需要推送到哪里？",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "值班群", "description": "发送摘要卡片到值班群"},
					{"label": "邮件列表", "description": "发送汇总记录到变更邮箱"},
				},
			},
			{
				"header":      "QA 验收",
				"question":    "自动化验收脚本在哪个节点触发？",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "切换前", "description": "先跑基线用例再切换"},
					{"label": "切换后", "description": "切流完成后立即回归"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAskWrappedTabBarThreeQuestionsSubmitOnlyCont(t *testing.T) {
	in := string(askTabWrapThreeInput(t))

	// 3 questions at 44 cols: continuation line has only "Submit".
	q1Blank := strings.Join([]string{
		"────────────────────────────────────────────",
		"  Ask  目标环境   发布窗口   回滚方式",
		"   Submit",
		"",
		"  本次演练先在哪个环境执行？",
		"  ❯ 1. 开发集群",
		"       先在开发环境验证流程",
		"    2. 预发集群",
		"       在预发环境做全量演练",
		"    3. 本地沙箱",
		"       仅在本机容器内验证",
		"    4. Type something else",
		"",
		"  enter to select · esc to cancel",
	}, "\n")

	q1NoBlank := strings.Replace(q1Blank, "   Submit\n\n  本次演练", "   Submit\n  本次演练", 1)
	q1ANSI := strings.Replace(q1Blank, "目标环境", "\x1b[7m目标环境\x1b[0m", 1)

	var q1Sem *PromptSemantic
	for name, scr := range map[string]string{
		"q1_blank_line":    q1Blank,
		"q1_no_blank_line": q1NoBlank,
		"q1_ansi_active":   q1ANSI,
	} {
		t.Run(name, func(t *testing.T) {
			sem, ok := ParseClaudePromptSemantic(scr)
			if !ok || sem.Kind != PromptKindClaudeAsk {
				t.Fatalf("parse ok=%v sem=%+v, want claude_ask", ok, sem)
			}
			if !sem.HasSubmitTab || !sem.TabWrapped {
				t.Fatalf("HasSubmitTab=%v TabWrapped=%v, want both true", sem.HasSubmitTab, sem.TabWrapped)
			}
			wantTabs := []PromptTab{
				{Label: "目标环境", Answered: false},
				{Label: "发布窗口", Answered: false},
				{Label: "回滚方式", Answered: false},
			}
			if len(sem.Tabs) != len(wantTabs) {
				t.Fatalf("tabs=%+v, want %+v", sem.Tabs, wantTabs)
			}
			for i := range wantTabs {
				if sem.Tabs[i] != wantTabs[i] {
					t.Fatalf("tab[%d]=%+v, want %+v", i, sem.Tabs[i], wantTabs[i])
				}
			}
			if sem.Question != "本次演练先在哪个环境执行？" {
				t.Fatalf("Question=%q, want clean question without tab bar", sem.Question)
			}
			if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in), "", sem) {
				t.Fatalf("own input rejected for %s", name)
			}
			if name == "q1_blank_line" {
				q1Sem = sem
				if top, end, bok := AskDialogBounds(strings.Split(scr, "\n")); !bok || top != 1 || end != 11 {
					t.Fatalf("AskDialogBounds = (%d, %d, %v), want (1, 11, true)", top, end, bok)
				}
			}
		})
	}

	// Q2 active (tab 1 answered with ✔, tab 2 highlighted, multi-select checkboxes + Next).
	q2Screen := strings.Join([]string{
		"────────────────────────────────────────────",
		"  Ask  目标环境 ✔   \x1b[7m发布窗口\x1b[0m   回滚方式",
		"   Submit",
		"",
		"  演练需要覆盖哪些时段？（可多选）",
		"  ❯ 1. [✔] 工作日白天",
		"           研发与值班均在线",
		"    2. [ ] 工作日夜间",
		"           低峰期流量较小",
		"    3. [ ] 周末上午",
		"           变更窗口更充裕",
		"    4. [ ] Type something else",
		"       Next",
		"",
		"  ↑/↓ to navigate · ←/→ to switch · space to toggle · esc to cancel",
	}, "\n")
	q2Sem, ok := ParseClaudePromptSemantic(q2Screen)
	if !ok || q2Sem.Kind != PromptKindClaudeAsk {
		t.Fatalf("q2 parse ok=%v sem=%+v", ok, q2Sem)
	}
	if !SamePromptTabSet(q1Sem, q2Sem) {
		t.Fatalf("expected SamePromptTabSet(q1, q2) == true; q1=%+v q2=%+v", q1Sem.Tabs, q2Sem.Tabs)
	}
	if !q2Sem.Tabs[0].Answered || q2Sem.Tabs[1].Answered || q2Sem.Tabs[2].Answered {
		t.Fatalf("q2 tabs=%+v, want tab 0 answered only", q2Sem.Tabs)
	}
	if q2Sem.Question != "演练需要覆盖哪些时段？（可多选）" {
		t.Fatalf("q2 Question=%q", q2Sem.Question)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in), "", q2Sem) {
		t.Fatal("q2 own input rejected")
	}

	// Single-character mutations on Q1 and Q2 must be rejected.
	for name, tc := range map[string]struct {
		sem      *PromptSemantic
		old, new string
	}{
		"q1_question_char":  {q1Sem, "哪个环境执行", "哪个节点执行"},
		"q1_question_punct": {q1Sem, "执行？", "执行。"},
		"q1_option_label":   {q1Sem, `"开发集群"`, `"测试集群"`},
		"q1_option_desc":    {q1Sem, "验证流程", "验证步骤"},
		"q1_header_char":    {q1Sem, `"回滚方式"`, `"回滚方案"`},
		"q2_question_char":  {q2Sem, "哪些时段", "哪些日期"},
		"q2_option_label":   {q2Sem, `"周末上午"`, `"周末下午"`},
		"q2_option_desc":    {q2Sem, "流量较小", "流量极小"},
		"q2_header_char":    {q2Sem, `"目标环境"`, `"目标集群"`},
	} {
		mut := strings.Replace(in, tc.old, tc.new, 1)
		if mut == in {
			t.Fatalf("mutation %s had no effect", name)
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(mut), "", tc.sem) {
			t.Errorf("mutation %s still matched", name)
		}
	}

	// Wrapped tab bar must be rejected when log questions omit headers.
	noHdr := askInput(t, "本次演练先在哪个环境执行？", "演练需要覆盖哪些时段？（可多选）", "异常时采用哪种回滚方式？")
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", noHdr, "", q1Sem) {
		t.Fatal("wrapped tab bar matched log input without headers")
	}
}

func TestAskWrappedTabBarFourQuestionsTabAndSubmitCont(t *testing.T) {
	in := string(askTabWrapFourInput(t))

	// 4 questions at 49 cols: continuation line has "<Tab4>   Submit" (with space inside Tab4).
	q1Screen := strings.Join([]string{
		"─────────────────────────────────────────────────",
		"  Ask  部署区域   日志级别   通知渠道",
		"   QA 验收   Submit",
		"",
		"  │ 本次同步先开放哪一个区域？它会决定首批镜像仓",
		"  │ 库和配置中心的切换顺序。",
		"  ❯ 1. 华北机房",
		"       优先切换核心节点并观察一小时",
		"    2. 华东机房",
		"       与备用链路一起灰度验证",
		"    3. 全区同步",
		"       所有区域按同一批次推进",
		"    4. Type something else",
		"",
		"  enter to select · esc to cancel",
	}, "\n")

	q1Sem, ok := ParseClaudePromptSemantic(q1Screen)
	if !ok || q1Sem.Kind != PromptKindClaudeAsk {
		t.Fatalf("q1 parse ok=%v sem=%+v", ok, q1Sem)
	}
	wantTabs := []PromptTab{
		{Label: "部署区域"},
		{Label: "日志级别"},
		{Label: "通知渠道"},
		{Label: "QA 验收"},
	}
	if !q1Sem.HasSubmitTab || !q1Sem.TabWrapped || len(q1Sem.Tabs) != 4 {
		t.Fatalf("q1 tabs=%+v hasSubmit=%v wrapped=%v", q1Sem.Tabs, q1Sem.HasSubmitTab, q1Sem.TabWrapped)
	}
	for i := range wantTabs {
		if q1Sem.Tabs[i] != wantTabs[i] {
			t.Fatalf("q1 tab[%d]=%+v, want %+v", i, q1Sem.Tabs[i], wantTabs[i])
		}
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in), "", q1Sem) {
		t.Fatal("q1 own input rejected")
	}

	// Q2 active (tab 1 answered with ✔).
	q2Screen := strings.Join([]string{
		"─────────────────────────────────────────────────",
		"  Ask  部署区域 ✔   日志级别   通知渠道",
		"   QA 验收   Submit",
		"",
		"  │ 切换期间服务端采用什么日志级别？这会影响磁盘",
		"  │ 占用和排障速度。",
		"  ❯ 1. 保持 info",
		"       只记录关键状态变更",
		"    2. 临时 debug",
		"       输出完整请求链路便于核查",
		"    3. Type something else",
		"",
		"  ←/→ to switch · enter to select · esc to cancel",
	}, "\n")
	q2Sem, ok := ParseClaudePromptSemantic(q2Screen)
	if !ok || q2Sem.Kind != PromptKindClaudeAsk {
		t.Fatalf("q2 parse ok=%v sem=%+v", ok, q2Sem)
	}
	if !SamePromptTabSet(q1Sem, q2Sem) {
		t.Fatalf("expected SamePromptTabSet(q1, q2) == true")
	}
	if !q2Sem.Tabs[0].Answered || q2Sem.Tabs[1].Answered || q2Sem.Tabs[2].Answered || q2Sem.Tabs[3].Answered {
		t.Fatalf("q2 tabs=%+v", q2Sem.Tabs)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in), "", q2Sem) {
		t.Fatal("q2 own input rejected")
	}

	// Q4 active (highlighted tab on the second line of the wrapped tab bar!).
	q4Screen := strings.Join([]string{
		"─────────────────────────────────────────────────",
		"  Ask  部署区域 ✔   日志级别 ✔   通知渠道 ✔",
		"   \x1b[7m QA 验收 \x1b[0m   Submit",
		"",
		"  自动化验收脚本在哪个节点触发？",
		"  ❯ 1. 切换前",
		"       先跑基线用例再切换",
		"    2. 切换后",
		"       切流完成后立即回归",
		"    3. Type something else",
		"",
		"  ←/→ to switch · enter to select · esc to cancel",
	}, "\n")
	q4Sem, ok := ParseClaudePromptSemantic(q4Screen)
	if !ok || q4Sem.Kind != PromptKindClaudeAsk {
		t.Fatalf("q4 parse ok=%v sem=%+v", ok, q4Sem)
	}
	if !SamePromptTabSet(q1Sem, q4Sem) {
		t.Fatalf("expected SamePromptTabSet(q1, q4) == true")
	}
	if !q4Sem.Tabs[0].Answered || !q4Sem.Tabs[1].Answered || !q4Sem.Tabs[2].Answered || q4Sem.Tabs[3].Answered {
		t.Fatalf("q4 tabs=%+v", q4Sem.Tabs)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in), "", q4Sem) {
		t.Fatal("q4 own input rejected")
	}

	// Compact Review page with wrapped 4-question tab bar.
	revScreen := strings.Join([]string{
		"─────────────────────────────────────────────────",
		"  Ask  部署区域 ✔   日志级别 ✔   通知渠道 ✔",
		"   QA 验收 ✔   Submit",
		"",
		"  部署区域:  华北机房",
		"  日志级别:  保持 info",
		"  通知渠道:  值班群",
		"  QA 验收:   切换后",
		"",
		"  ❯ 1. Submit answers",
		"    2. Cancel",
		"",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
	}, "\n")
	revSem, ok := ParseClaudePromptSemantic(revScreen)
	if !ok || revSem.Kind != PromptKindClaudeReview {
		t.Fatalf("rev parse ok=%v sem=%+v", ok, revSem)
	}
	if len(revSem.Tabs) != 4 || len(revSem.ReviewEntries) != 4 || !revSem.Tabs[3].Answered {
		t.Fatalf("rev tabs=%+v entries=%+v", revSem.Tabs, revSem.ReviewEntries)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in), "", revSem) {
		t.Fatal("wrapped compact review rejected")
	}

	// Single-character mutations across Q1, Q2, Q4, and line-2 header must be rejected.
	for name, tc := range map[string]struct {
		sem      *PromptSemantic
		old, new string
	}{
		"q1_question_char": {q1Sem, "切换顺序。", "切换次序。"},
		"q1_option_label":  {q1Sem, `"华北机房"`, `"华南机房"`},
		"q1_line2_header":  {q1Sem, `"QA 验收"`, `"QA 校验"`},
		"q2_question_char": {q2Sem, "排障速度", "排查速度"},
		"q2_option_label":  {q2Sem, `"保持 info"`, `"保持 warn"`},
		"q4_question_char": {q4Sem, "哪个节点触发", "哪个阶段触发"},
		"q4_option_desc":   {q4Sem, "立即回归", "立即校验"},
		"rev_line2_header": {revSem, `"QA 验收"`, `"QA 复核"`},
	} {
		mut := strings.Replace(in, tc.old, tc.new, 1)
		if mut == in {
			t.Fatalf("mutation %s had no effect", name)
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(mut), "", tc.sem) {
			t.Errorf("mutation %s still matched", name)
		}
	}
}

func TestAskWrappedTabBarLegacyAndThreeLineWrap(t *testing.T) {
	in4 := string(askTabWrapFourInput(t))

	// Legacy icon-prefixed wrapped tab bar (☐/☒/✔) with Q2 active.
	legacyQ2 := strings.Join([]string{
		"─────────────────────────────────────────────────",
		"←  ☒ 部署区域  ☐ 日志级别  ☐ 通知渠道",
		"   ☐ QA 验收  ✔ Submit  →",
		"",
		"  切换期间服务端采用什么日志级别？这会影响磁盘",
		"  占用和排障速度。",
		"  ❯ 1. 保持 info",
		"       只记录关键状态变更",
		"    2. 临时 debug",
		"       输出完整请求链路便于核查",
		"    3. Type something else",
		"",
		"  enter to select · esc to cancel",
	}, "\n")
	semLeg, ok := ParseClaudePromptSemantic(legacyQ2)
	if !ok || semLeg.Kind != PromptKindClaudeAsk {
		t.Fatalf("legacy wrapped parse ok=%v sem=%+v", ok, semLeg)
	}
	if !semLeg.HasSubmitTab || !semLeg.TabWrapped || len(semLeg.Tabs) != 4 || !semLeg.Tabs[0].Answered || semLeg.Tabs[3].Label != "QA 验收" {
		t.Fatalf("legacy wrapped tabs=%+v hasSubmit=%v wrapped=%v", semLeg.Tabs, semLeg.HasSubmitTab, semLeg.TabWrapped)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in4), "", semLeg) {
		t.Fatal("legacy wrapped Q2 rejected")
	}
	if mut := strings.Replace(in4, "临时 debug", "临时 trace", 1); ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(mut), "", semLeg) {
		t.Fatal("legacy wrapped Q2 accepted mutated option")
	}

	// 3-line wrapped new-style tab bar.
	threeLine := strings.Join([]string{
		"────────────────────────────────────────",
		"  Ask  部署区域 ✔   日志级别",
		"   通知渠道   QA 验收",
		"   Submit",
		"",
		"  切换期间服务端采用什么日志级别？这会影响磁盘",
		"  占用和排障速度。",
		"  ❯ 1. 保持 info",
		"       只记录关键状态变更",
		"    2. 临时 debug",
		"       输出完整请求链路便于核查",
		"    3. Type something else",
		"",
		"  enter to select · esc to cancel",
	}, "\n")
	sem3, ok := ParseClaudePromptSemantic(threeLine)
	if !ok || sem3.Kind != PromptKindClaudeAsk {
		t.Fatalf("3-line wrapped parse ok=%v sem=%+v", ok, sem3)
	}
	if len(sem3.Tabs) != 4 || !sem3.TabWrapped || !sem3.HasSubmitTab || !sem3.Tabs[0].Answered {
		t.Fatalf("3-line wrapped tabs=%+v", sem3.Tabs)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(in4), "", sem3) {
		t.Fatal("3-line wrapped Q2 rejected")
	}
}

func TestAskWrappedTabBarStrictSubmitQuestionNotSwallowed(t *testing.T) {
	makeTwoIn := func(q1 string) json.RawMessage {
		b, err := json.Marshal(map[string]any{
			"questions": []map[string]any{
				{
					"header":   "部署区域",
					"question": q1,
					"options": []map[string]any{
						{"label": "立即执行", "description": "马上提交变更"},
						{"label": "暂缓执行", "description": "等待下个窗口"},
					},
				},
				{
					"header":   "通知渠道",
					"question": "结果发到哪里？",
					"options": []map[string]any{
						{"label": "值班群", "description": "群内通知"},
						{"label": "邮件", "description": "邮件通知"},
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// (1) Complete single-line tab bar followed by a question starting with "Submit".
	t.Run("single_line_bar_then_submit_question", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────────────",
			"  Ask  部署区域   通知渠道   Submit",
			"  Submit",
			"  the deployment plan now?",
			"  ❯ 1. 立即执行",
			"       马上提交变更",
			"    2. 暂缓执行",
			"       等待下个窗口",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
		sem, ok := ParseClaudePromptSemantic(scr)
		if !ok || sem.Kind != PromptKindClaudeAsk {
			t.Fatalf("parse ok=%v sem=%+v", ok, sem)
		}
		if sem.TabWrapped || len(sem.Tabs) != 2 {
			t.Fatalf("tabs=%+v wrapped=%v", sem.Tabs, sem.TabWrapped)
		}
		if !strings.HasPrefix(sem.Question, "Submit") {
			t.Fatalf("Question=%q lost leading Submit", sem.Question)
		}
		if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeTwoIn("Submit\nthe deployment plan now?"), "", sem) {
			t.Fatal("question starting with Submit rejected")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeTwoIn("the deployment plan now?"), "", sem) {
			t.Fatal("question missing leading Submit falsely matched")
		}
	})

	// (2) Wrapped tab bar whose continuation is "Submit" followed directly by a question starting with "Submit".
	t.Run("wrapped_bar_then_submit_question", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────",
			"  Ask  部署区域   通知渠道",
			"   Submit",
			"  Submit the deployment plan now?",
			"  ❯ 1. 立即执行",
			"       马上提交变更",
			"    2. 暂缓执行",
			"       等待下个窗口",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
		sem, ok := ParseClaudePromptSemantic(scr)
		if !ok || sem.Kind != PromptKindClaudeAsk {
			t.Fatalf("parse ok=%v sem=%+v", ok, sem)
		}
		if !sem.TabWrapped || len(sem.Tabs) != 2 {
			t.Fatalf("tabs=%+v wrapped=%v", sem.Tabs, sem.TabWrapped)
		}
		if sem.Question != "Submit the deployment plan now?" {
			t.Fatalf("Question=%q, want Submit the deployment plan now?", sem.Question)
		}
		if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeTwoIn("Submit the deployment plan now?"), "", sem) {
			t.Fatal("question starting with Submit after wrapped bar rejected")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeTwoIn("the deployment plan now?"), "", sem) {
			t.Fatal("question missing Submit falsely matched")
		}
	})

	// (3) Single-question "Ask · Header" or legacy "☐ Header" followed by "Submit" / "✔ Submit".
	for name, head := range map[string]string{
		"new_lone_tab_submit":         "  Ask · 部署区域\n  Submit\n  the deployment plan now?",
		"legacy_lone_tab_submit":      "  ☐ 部署区域\n  Submit\n  the deployment plan now?",
		"legacy_lone_tab_tick_submit": "  ☐ 部署区域\n  ✔ Submit\n  the deployment plan now?",
	} {
		t.Run(name, func(t *testing.T) {
			scr := strings.Join([]string{
				"────────────────────────────────────────",
				head,
				"  ❯ 1. 立即执行",
				"       马上提交变更",
				"    2. 暂缓执行",
				"       等待下个窗口",
				"    3. Type something else",
				"",
				"  enter to select · esc to cancel",
			}, "\n")
			sem, ok := ParseClaudePromptSemantic(scr)
			if !ok || sem.Kind != PromptKindClaudeAsk {
				t.Fatalf("parse ok=%v sem=%+v", ok, sem)
			}
			if sem.TabWrapped || sem.HasSubmitTab || len(sem.Tabs) != 1 {
				t.Fatalf("tabs=%+v hasSubmit=%v wrapped=%v, want single lone tab", sem.Tabs, sem.HasSubmitTab, sem.TabWrapped)
			}
			if !strings.Contains(sem.Question, "Submit") {
				t.Fatalf("Question=%q swallowed Submit", sem.Question)
			}
		})
	}

	// (4) Extra bogus label on wrapped continuation line ("额外假题签   Submit") must be rejected against log headers.
	t.Run("spoofed_wrapped_tab_rejected_by_headers", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────",
			"  Ask  部署区域   通知渠道",
			"   额外假题签   Submit",
			"",
			"  Submit the deployment plan now?",
			"  ❯ 1. 立即执行",
			"       马上提交变更",
			"    2. 暂缓执行",
			"       等待下个窗口",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
		sem, ok := ParseClaudePromptSemantic(scr)
		if !ok {
			t.Fatal("expected screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeTwoIn("Submit the deployment plan now?"), "", sem) {
			t.Fatal("spoofed extra tab label on continuation line must be rejected against log headers")
		}
	})

	// (5) Incomplete "Ask  H1   H2" followed by "Submit the deployment plan now?" must NOT be treated as a wrapped tab bar.
	t.Run("incomplete_bar_submit_prose_not_swallowed", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────",
			"  Ask  部署区域   通知渠道",
			"  Submit the deployment plan now?",
			"  ❯ 1. 立即执行",
			"       马上提交变更",
			"    2. 暂缓执行",
			"       等待下个窗口",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
		sem, ok := ParseClaudePromptSemantic(scr)
		if !ok {
			t.Fatal("expected screen to parse via Type something else")
		}
		if len(sem.Tabs) != 0 || sem.HasSubmitTab {
			t.Fatalf("tabs=%+v hasSubmit=%v, want no tab bar", sem.Tabs, sem.HasSubmitTab)
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeTwoIn("Submit the deployment plan now?"), "", sem) {
			t.Fatal("incomplete bar with prose line must not match")
		}
	})
}
