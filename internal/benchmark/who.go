package benchmark

import "github.com/GlediLami/kubetective/internal/model"

// WhoVerdict grades the answer to who has to act.
type WhoVerdict string

const (
	WhoRight   WhoVerdict = "right"
	WhoUnclear WhoVerdict = "unclear" // the engine did not commit, although one side is right
	WhoWrong   WhoVerdict = "wrong"   // it blamed somebody who does not have to act
)

// noSide is the expectation of a scenario in which nothing is wrong.
const noSide = "none"

// gradeWho treats an unclear answer as a miss and not as a mistake. Blame where
// the truth is unclear is a mistake.
func gradeWho(want string, got *model.Who) WhoVerdict {
	switch {
	case want == "":
		return ""
	case sideOf(got) == want:
		return WhoRight
	case got != nil && got.Side == model.SideUnclear && want != noSide:
		return WhoUnclear
	}
	return WhoWrong
}

func sideOf(w *model.Who) string {
	if w == nil {
		return noSide
	}
	return string(w.Side)
}

func reasonOf(w *model.Who) string {
	if w == nil {
		return "no answer"
	}
	return w.Reason
}

// WhoTally counts the grades of a suite.
type WhoTally struct{ Right, Unclear, Wrong int }

// Who counts how often the engine named the right side, none, or a wrong one.
func (s *SuiteResult) Who() WhoTally {
	var t WhoTally
	for i := range s.Results {
		switch s.Results[i].Who {
		case WhoRight:
			t.Right++
		case WhoUnclear:
			t.Unclear++
		case WhoWrong:
			t.Wrong++
		}
	}
	return t
}
