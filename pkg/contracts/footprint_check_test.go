package contracts

import "testing"

func TestTipsHashAndFreshness(t *testing.T) {
	a := map[string]string{"x": "1", "y": "2"}
	if TipsHash(a) != TipsHash(map[string]string{"y": "2", "x": "1"}) {
		t.Error("hash must not depend on map order")
	}
	for name, other := range map[string]map[string]string{
		"tip moved": {"x": "1", "y": "3"}, "member left": {"x": "1"}, "member joined": {"x": "1", "y": "2", "z": "3"},
		"renamed": {"x": "1", "w": "2"},
	} {
		if TipsHash(a) == TipsHash(other) {
			t.Errorf("%s: same hash", name)
		}
	}
	c := FootprintBagCheck{TipsHash: TipsHash(a), CentralSHA: "c1", Name: "n", Answer: AnswerYes}
	moved := map[string]string{"x": "9", "y": "2"}
	if !c.AnswerFreshFor(a, "c1") || c.AnswerFreshFor(a, "c2") || c.AnswerFreshFor(moved, "c1") || c.AnswerFreshFor(a, "") {
		t.Error("the answer needs both tips and central to match")
	}
	if !c.NameFreshFor(a) || c.NameFreshFor(moved) {
		t.Error("the name needs the tips to match")
	}
	if (FootprintBagCheck{TipsHash: TipsHash(a), CentralSHA: "c1", Name: "n"}).AnswerFreshFor(a, "c1") {
		t.Error("a name-only row has no answer to be fresh")
	}
}
