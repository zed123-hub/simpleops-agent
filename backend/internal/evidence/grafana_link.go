package evidence

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// GrafanaExploreLink 生成一个 Grafana Explore 链接：
// 点开后直接显示这条 PromQL 在指定时间段内的图表。
//
// 链接格式参考 Grafana 官方文档（Explore → Generating Explore URLs）：
//
//	{grafana}/explore?schemaVersion=1&orgId=1&panes={"pane":{"datasource":"<uid>",
//	  "queries":[{"refId":"A","expr":"<PromQL>","datasource":{...}}],
//	  "range":{"from":"<毫秒>","to":"<毫秒>"}}}
//
// https://grafana.com/docs/grafana/latest/visualizations/explore/get-started-with-explore/
func GrafanaExploreLink(grafanaURL string, orgID int, datasourceUID, promQL string, from, to time.Time) (string, error) {
	return GrafanaExploreLinkFor("prometheus", grafanaURL, orgID, datasourceUID, promQL, from, to)
}

// GrafanaExploreLinkFor 和 GrafanaExploreLink 一样，datasourceType 是数据源类型：prometheus 或 loki。
// Loki 数据源的查询同样写在 expr 里，Explore 打开后显示这段时间的日志。
func GrafanaExploreLinkFor(datasourceType, grafanaURL string, orgID int, datasourceUID, expr string, from, to time.Time) (string, error) {
	type datasourceRef struct {
		Type string `json:"type"`
		UID  string `json:"uid"`
	}
	type query struct {
		RefID      string        `json:"refId"`
		Expr       string        `json:"expr"`
		Datasource datasourceRef `json:"datasource"`
	}
	type timeRange struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	type pane struct {
		Datasource string    `json:"datasource"`
		Queries    []query   `json:"queries"`
		Range      timeRange `json:"range"`
	}

	panes := map[string]pane{
		"simpleops": {
			Datasource: datasourceUID,
			Queries: []query{{
				RefID:      "A",
				Expr:       expr,
				Datasource: datasourceRef{Type: datasourceType, UID: datasourceUID},
			}},
			Range: timeRange{
				From: fmt.Sprintf("%d", from.UnixMilli()),
				To:   fmt.Sprintf("%d", to.UnixMilli()),
			},
		},
	}
	panesJSON, err := json.Marshal(panes)
	if err != nil {
		return "", err
	}

	params := url.Values{}
	params.Set("schemaVersion", "1")
	params.Set("orgId", fmt.Sprintf("%d", orgID))
	params.Set("panes", string(panesJSON))
	return strings.TrimRight(grafanaURL, "/") + "/explore?" + params.Encode(), nil
}
