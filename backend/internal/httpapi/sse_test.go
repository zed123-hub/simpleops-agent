package httpapi

import "testing"

// 补发的事件在 data 里多一个 ago_ms；实时推送的、不是对象的原样不动。
func TestWithAgo(t *testing.T) {
	cases := []struct {
		payload string
		ago     int64
		want    string
	}{
		{`{}`, 1500, `{"ago_ms":1500}`},
		{`{"model":"glm"}`, 20, `{"ago_ms":20,"model":"glm"}`},
		{`{"model":"glm"}`, 0, `{"model":"glm"}`},
		{`"text"`, 30, `"text"`},
	}
	for _, c := range cases {
		if got := string(withAgo([]byte(c.payload), c.ago)); got != c.want {
			t.Errorf("withAgo(%s, %d) = %s，应为 %s", c.payload, c.ago, got, c.want)
		}
	}
}
