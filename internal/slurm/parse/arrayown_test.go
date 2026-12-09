package parse

import "testing"

func TestArrayOwn(t *testing.T) {
	raw := "25                                              13                                              1                                               \n" +
		"26                                              13                                              2                                               \n" +
		"30                                              N/A                                             N/A                                             \n" +
		"bad line\n"
	got, warns := ArrayOwn([]byte(raw))
	if len(got) != 2 || got["13_1"] != "25" || got["13_2"] != "26" {
		t.Errorf("own numbers = %v", got)
	}
	if len(warns) != 1 {
		t.Errorf("warnings = %v", warns)
	}
	if got, _ := ArrayOwn(nil); got == nil || len(got) != 0 {
		t.Errorf("empty input = %v", got)
	}
}
