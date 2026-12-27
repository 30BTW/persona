package kb

import "testing"

func TestAutomatedStatusSummaryBoundaries(t *testing.T) {
	for _, text := range []string{
		"Post-deploy health check revision 123abc456 failures=12",
		"巡检在 06:45、07:47、08:54 连续发现同一问题，needs_you=8。巡检为只读，未自动回退。", // i18n-ignore: status fixture
		"巡检只读，failures=1，未触发自动回滚。",                                // i18n-ignore: status fixture
		"Read-only monitoring found errors=4 at 06:45 and 07:47",
	} {
		if !AutomatedStatus(text) {
			t.Errorf("missed automated report %q", text)
		}
	}
	for _, text := range []string{
		"Monitoring project 123456789 approved quantity=8",
		"Review revision 123abc456 failures=12",
		"Read-only monitoring assigned to the project lead at 06:45, quota=8",
		"Status report: review tickets at 06:45 and 07:47, owners=2",
		"巡检项目负责人决定订单 123456789 数量=8，预算只读。", // i18n-ignore: business decision fixture
		"巡检为只读，未自动回退。",                     // i18n-ignore: no counter
	} {
		if AutomatedStatus(text) {
			t.Errorf("unexpected automated report %q", text)
		}
	}
}

func TestAutomatedReportCounters(t *testing.T) {
	for _, s := range []string{"【定时巡检播报】错误数：0", "[监控巡检] pending: 2", "巡检 错误数0 延迟 26ms", "monitoring pending：3 errors: 0"} { // i18n-ignore
		if !AutomatedStatus(s) {
			t.Error(s)
		}
	}
	if AutomatedStatus("How to change monitoring pending: 2?") {
		t.Fatal("ordinary question")
	}
}

func TestHealthBroadcastGrammar(t *testing.T) {
	for _, s := range []string{"[Health Check] 11:30 agent OK, 0 errors, latency 23ms, no alerts", "【自动探活】服务正常，异常数 0，失败 0，队列积压 0", "【服务巡检】status OK, latency 8ms, 无告警", "09:10 例行健康检查通过，在服进程正常，零报错未触发回滚", "【心跳播报】pending 2, latency 10ms"} { // i18n-ignore
		if !AutomatedStatus(s) {
			t.Error(s)
		}
	}
	for _, s := range []string{"上次监控巡检报错的根因是什么？", "How do health checks calculate latency 12ms?", "健康检查通过后怎么回滚？"} { // i18n-ignore
		if AutomatedStatus(s) {
			t.Error(s)
		}
	}
}
