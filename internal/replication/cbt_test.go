package replication

import (
	"reflect"
	"testing"
)

func validWindowsCBTMap() CBTMap {
	return CBTMap{
		Version:    1,
		Provider:   WindowsCBTProvider,
		DiskID:     "00112233445566778899aabbccddeeff",
		BaseSHA256: "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
		Size:       2*blockSize + 4096,
		SectorSize: 512,
		Pages:      []CBTPage{{CBTRange: CBTRange{Offset: 0, Length: 2*blockSize + 4096}, Changed: []CBTRange{{Offset: blockSize, Length: blockSize}, {Offset: 2 * blockSize, Length: 4096}}}},
		Windows:    &WindowsCBTCheckpoint{Base: "base-001", Final: "final-002", Continuous: true, CleanShutdown: true},
	}
}

func TestWindowsCBTMapCandidatesAndTailBlock(t *testing.T) {
	got, err := validWindowsCBTMap().Candidates()
	if err != nil {
		t.Fatal(err)
	}
	want := []CBTRange{{Offset: blockSize, Length: blockSize + 4096}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Candidates() = %+v, want %+v", got, want)
	}
}

func TestWindowsCBTMapRejectsBrokenCoverageAndContinuity(t *testing.T) {
	valid := validWindowsCBTMap()
	cases := map[string]func(*CBTMap){
		"missing page":     func(m *CBTMap) { m.Pages = nil },
		"gap":              func(m *CBTMap) { m.Pages[0].Offset = 512 },
		"lost continuity":  func(m *CBTMap) { m.Windows.Continuous = false },
		"unclean shutdown": func(m *CBTMap) { m.Windows.CleanShutdown = false },
		"same checkpoint":  func(m *CBTMap) { m.Windows.Final = m.Windows.Base },
		"wrong disk id":    func(m *CBTMap) { m.DiskID = "not-a-guid" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			candidate.Pages = append([]CBTPage(nil), valid.Pages...)
			checkpoint := *valid.Windows
			candidate.Windows = &checkpoint
			mutate(&candidate)
			if _, err := candidate.Candidates(); err == nil {
				t.Fatal("invalid CBT map was accepted")
			}
		})
	}
}
