package evidence

import "testing"

func TestRound2Citations(t *testing.T) {
	var items []Evidence
	for _, id := range []string{"E1", "E2", "E3", "E4", "E5", "M1"} {
		items = append(items, Evidence{ID: id})
	}
	for in, want := range map[string]string{
		"结论 [E1, E2]。":                       "结论 [E1][E2]。",
		"结论 [E1/E2]。":                        "结论 [E1][E2]。",
		"结论 [E1-E3]。":                        "结论 [E1][E2][E3]。",
		"结论 [E1、2]。":                         "结论 [E1][E2]。",
		"结论（E1、E2）。":                         "结论[E1][E2]。",
		"结论（E1～E3）。":                         "结论[E1][E2][E3]。",
		"结论【E1】【M1】。":                        "结论[E1][M1]。",
		"结论（E1、E9）。":                         "结论（E1、E9）。",
		"接口（E1/1）、[E1/0/1]。":                 "接口（E1/1）、[E1/0/1]。",
		"型号（E3-14）和 (E5-2680)":               "型号（E3-14）和 (E5-2680)",
		"型号（E3-4）":                           "型号（E3-4）",
		"```a``` 后面 [E1, E2]":                "```a``` 后面 [E1][E2]",
		"```go\nx[E1, E2]\n```\n正文 [E1, E2]": "```go\nx[E1, E2]\n```\n正文 [E1][E2]",
	} {
		if got := NormalizeCitations(in, items); got != want {
			t.Errorf("%q\n得到 %q\n应为 %q", in, got, want)
		}
	}
}
