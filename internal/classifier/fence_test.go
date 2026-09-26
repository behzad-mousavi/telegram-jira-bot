package classifier

import "testing"

func TestStripJSONFences(t *testing.T) {
	cases := map[string]string{
		"```json\n{\"tasks\": []}\n```":                  "{\"tasks\": []}",
		"```\n{\"tasks\": []}\n```":                      "{\"tasks\": []}",
		"{\"tasks\": []}":                                "{\"tasks\": []}",
		"Here is the JSON:\n```json\n{\"tasks\":1}\n```": "{\"tasks\":1}",
		"Sure! {\"tasks\": 2} hope that helps":           "{\"tasks\": 2}",
		"  \n{\"tasks\": []}\n  ":                        "{\"tasks\": []}",
	}
	for in, want := range cases {
		if got := stripJSONFences(in); got != want {
			t.Errorf("stripJSONFences(%q) = %q, want %q", in, got, want)
		}
	}
}
