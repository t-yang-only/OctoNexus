package dubias

import "testing"

func TestGenerateChallengesIncludesLanguage(t *testing.T) {
	for i := 0; i < 50; i++ {
		challenges := generateChallenges(3)
		if len(challenges) != 3 {
			t.Fatalf("expected 3 challenges, got %d", len(challenges))
		}
		seen := map[int]bool{}
		for _, challenge := range challenges {
			if challenge.Lang == "" {
				t.Fatalf("challenge %s missing language", challenge.ID)
			}
			if challenge.ExpectedCount < 292 || challenge.ExpectedCount > 332 {
				t.Fatalf("unexpected count %d", challenge.ExpectedCount)
			}
			if seen[challenge.ExpectedCount] {
				t.Fatalf("duplicate challenge count %d", challenge.ExpectedCount)
			}
			seen[challenge.ExpectedCount] = true
		}
	}
}
