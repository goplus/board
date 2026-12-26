package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The proposal, README and interactive example use the same dataset. Run the
// published requests in order so a change to metadata cannot break a retry.
func TestPublishedExamples(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(readme), "## Publish and query points")
	_, after, ok := strings.Cut(section, "--data '")
	example, _, closed := strings.Cut(after, "'")
	if !ok || !closed || !json.Valid([]byte(example)) {
		t.Fatal("expected a JSON batch in the README curl example")
	}

	s := &service{db: testDB(t), key: []byte("test key")}
	h := s.handler()
	const id = "shop.latency"
	const path = "/v1/datasets/" + id
	const post = path + "/points"
	if _, err := s.db.Exec(`INSERT INTO board_datasets(id,owner_id,title,unit,series)
		VALUES ($1,42,'Latency','ms','{East,West}')`, id); err != nil {
		t.Fatal(err)
	}
	insert := testToken(t, s, id, grant{Insert: true})
	recent := testToken(t, s, id, grant{Rewrite: "recent"})
	const proposal = `{"x":"build-42","order":42,"y":[27.2,31.8],"meta":{"Release":"https://example.org/releases/42"}}`
	const missing = `{"x":"build-41","order":41,"y":[29,null]}`
	const corrected = `{"x":"build-41","order":41,"y":[29,34]}`
	for _, body := range []string{batch(proposal), example, example, batch(missing)} {
		checkAPI(t, h, "POST", post, insert, body, 204)
	}
	checkAPI(t, h, "POST", post, insert, batch(corrected), 403)
	checkAPI(t, h, "POST", post, recent, batch(corrected), 204)
	var result struct{ Points []point }
	body := checkAPI(t, h, "GET", path+"?limit=200", "", "", 200)
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err)
	}
	p := result.Points
	if len(p) != 3 || p[0].X != "build-40" || p[1].X != "build-41" || p[2].X != "build-42" || string(p[1].Y[1]) != "34" {
		t.Fatalf("unexpected example chart: %s", body)
	}
}
