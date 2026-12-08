//go:build assistmodel

// Command assisteval measures Trdin Assist on held-out questions
// (pkg/assist/testdata/eval.json): the keyword matcher, and the embedding
// model with the thresholds that answer most without wrong answers. Run it
// after changing help topics, and copy the printed thresholds to main.go.
//
//	go run -tags assistmodel ./cmd/assisteval -topics topics.json \
//	  -model /path/to/model -ort /path/to/libonnxruntime.so
//
// topics.json is the active help topics as JSON: [{id, title_en,
// title_ar, examples}], e.g. from
//
//	SELECT json_agg(json_build_object('id', id, 'title_en', title_en,
//	  'title_ar', title_ar, 'examples', examples)) FROM help_topics WHERE is_active;
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"

	"dailzo/pkg/assist"
	"dailzo/pkg/assist/onnxembed"
)

type topic struct {
	ID       string   `json:"id"`
	TitleEn  string   `json:"title_en"`
	TitleAr  string   `json:"title_ar"`
	Examples []string `json:"examples"`
}

// noneOK counts out-of-scope questions not answered; nonePerson those of
// them that got the fallback, which offers a person.
type result struct{ right, wrong, suggestOK, suggestMiss, gaveUp, noneOK, nonePerson, noneWrong int }

func (r result) String() string {
	n := r.right + r.wrong + r.suggestOK + r.suggestMiss + r.gaveUp
	return fmt.Sprintf("in scope %d: right %d (%d%%), WRONG %d, suggested incl. right %d, suggested wrong %d, offered a person %d | out of scope %d: offered a person %d, suggested %d, WRONG %d",
		n, r.right, 100*r.right/max(n, 1), r.wrong, r.suggestOK, r.suggestMiss, r.gaveUp, r.noneOK+r.noneWrong, r.nonePerson, r.noneOK-r.nonePerson, r.noneWrong)
}

type q struct {
	want, text string
	scored     []assist.Scored
}

func score(qs []q, th assist.Thresholds) result {
	var r result
	for _, x := range qs {
		d := assist.Decide(x.scored, th)
		switch {
		case x.want == "_none" && d.Kind == assist.Answer:
			r.noneWrong++
		case x.want == "_none":
			r.noneOK++
			if d.Kind == assist.Fallback {
				r.nonePerson++
			}
		case d.Kind == assist.Answer && d.TopicID == x.want:
			r.right++
		case d.Kind == assist.Answer:
			r.wrong++
		case d.Kind == assist.Suggest && contains(d.Suggestions, x.want):
			r.suggestOK++
		case d.Kind == assist.Suggest:
			r.suggestMiss++
		default:
			r.gaveUp++
		}
	}
	return r
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func readJSON(path string, v any) {
	b, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		log.Fatalf("%s: %v", path, err)
	}
}

func main() {
	topicsPath := flag.String("topics", "topics.json", "active help topics as JSON")
	evalPath := flag.String("eval", "pkg/assist/testdata/eval.json", "held-out questions by topic id (_none: should not be answered)")
	modelDir := flag.String("model", "", "folder with model.onnx and tokenizer.json")
	ortLib := flag.String("ort", "", "path to the onnxruntime shared library")
	maxWrong := flag.Float64("max-wrong", 0.02, "largest share of wrong answers allowed when picking thresholds")
	verbose := flag.Bool("v", false, "list the questions answered wrongly")
	flag.Parse()

	var ts []topic
	readJSON(*topicsPath, &ts)
	var ev map[string][]string
	readJSON(*evalPath, &ev)
	list := make([]assist.Topic, 0, len(ts))
	for _, t := range ts {
		list = append(list, assist.Topic{ID: t.ID, Examples: append([]string{t.TitleEn, t.TitleAr}, t.Examples...)})
	}
	wants := make([]string, 0, len(ev))
	for w := range ev {
		wants = append(wants, w)
	}
	sort.Strings(wants)

	run := func(m assist.Matcher) []q {
		var qs []q
		for _, w := range wants {
			for _, text := range ev[w] {
				qs = append(qs, q{want: w, text: text, scored: m.Match(text, list)})
			}
		}
		return qs
	}

	kw := assist.KeywordMatcher{}
	fmt.Println("keyword:  ", score(run(kw), kw.Thresholds()))

	model, closeModel, err := onnxembed.Load(*modelDir, *ortLib)
	if err != nil {
		log.Fatal(err)
	}
	defer closeModel()
	em := assist.NewEmbedMatcher(model, assist.Thresholds{})
	qs := run(em)
	total := len(qs)
	var best assist.Thresholds
	var bestR result
	found := false
	for a := 0.70; a <= 0.98; a += 0.005 {
		for s := 0.60; s < a; s += 0.005 {
			for _, tie := range []float64{0.005, 0.01, 0.015, 0.02, 0.03} {
				th := assist.Thresholds{Answer: a, Suggest: s, Tie: tie}
				r := score(qs, th)
				if float64(r.wrong+r.noneWrong) > *maxWrong*float64(total) {
					continue
				}
				better := !found || r.right > bestR.right ||
					(r.right == bestR.right && r.suggestOK > bestR.suggestOK) ||
					(r.right == bestR.right && r.suggestOK == bestR.suggestOK && r.noneOK > bestR.noneOK) ||
					(r.right == bestR.right && r.suggestOK == bestR.suggestOK && r.noneOK == bestR.noneOK && r.nonePerson > bestR.nonePerson)
				if better {
					best, bestR, found = th, r, true
				}
			}
		}
	}
	if !found {
		log.Fatal("no thresholds keep wrong answers under the limit")
	}
	fmt.Printf("embedding: %s\nthresholds: Answer %.3f, Suggest %.2f, Tie %.3f\n", bestR, best.Answer, best.Suggest, best.Tie)
	if *verbose {
		for _, x := range qs {
			d := assist.Decide(x.scored, best)
			if d.Kind == assist.Answer && d.TopicID != x.want {
				fmt.Printf("  wrong: %q → %s (wanted %s)\n", x.text, d.TopicID, x.want)
			}
		}
		// Per topic, and the questions it only suggested, with the top
		// scores: shows which topics are too close to each other.
		for _, w := range wants {
			n, right := 0, 0
			var unsure []string
			for _, x := range qs {
				if x.want != w {
					continue
				}
				n++
				d := assist.Decide(x.scored, best)
				if d.Kind == assist.Answer && d.TopicID == w {
					right++
					continue
				}
				if d.Kind == assist.Answer {
					continue
				}
				top := ""
				for i := 0; i < len(x.scored) && i < 2; i++ {
					top += fmt.Sprintf(" %s %.3f", x.scored[i].TopicID, x.scored[i].Score)
				}
				unsure = append(unsure, fmt.Sprintf("%q:%s", x.text, top))
			}
			fmt.Printf("%s: right %d of %d\n", w, right, n)
			for _, u := range unsure {
				fmt.Println("    not answered:", u)
			}
		}
	}
}
