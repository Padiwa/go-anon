package anonymizer

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bornholm/go-anon/pkg/ner"
)

// surfaceRecognizer détecte chaque occurrence, en mot entier, des formes qu'on
// lui donne, les plus longues d'abord, sans chevauchement. Il permet de tester
// plusieurs segments d'une session, où mockRecognizer rendrait les mêmes
// offsets à chaque appel.
type surfaceRecognizer struct {
	surfaces map[string]ner.EntityType
}

func names(surfaces ...string) *surfaceRecognizer {
	r := &surfaceRecognizer{surfaces: make(map[string]ner.EntityType)}
	for _, s := range surfaces {
		r.surfaces[s] = ner.TypePER
	}
	return r
}

func (r *surfaceRecognizer) Recognize(_ context.Context, text string) ([]ner.Entity, error) {
	forms := make([]string, 0, len(r.surfaces))
	for s := range r.surfaces {
		forms = append(forms, s)
	}
	sort.Slice(forms, func(i, j int) bool {
		if len(forms[i]) != len(forms[j]) {
			return len(forms[i]) > len(forms[j])
		}
		return forms[i] < forms[j]
	})
	covered := make([]bool, len(text))
	var out []ner.Entity
	for _, form := range forms {
		for pos := 0; ; {
			idx := strings.Index(text[pos:], form)
			if idx < 0 {
				break
			}
			start, end := pos+idx, pos+idx+len(form)
			pos = start + 1
			if !isWordBoundary(text, start, end) {
				continue
			}
			free := true
			for i := start; i < end; i++ {
				if covered[i] {
					free = false
					break
				}
			}
			if !free {
				continue
			}
			for i := start; i < end; i++ {
				covered[i] = true
			}
			out = append(out, ner.Entity{Text: form, Type: r.surfaces[form], Start: start, End: end, Confidence: 1})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out, nil
}

// mergeConfig est la configuration des tests du rapprochement : passes
// désactivées, pour ne mesurer que l'attribution.
func mergeConfig() Config {
	return Config{Strategy: TagReplace, ConsistentMap: true, MergeNameVariants: true, Passes: []AnonymizePass{}}
}

func anonymizeWith(t *testing.T, cfg Config, rec Recognizer, text string, opts ...AnonymizeOption) *Result {
	t.Helper()
	res, err := New(rec, cfg).Anonymize(context.Background(), text, append([]AnonymizeOption{WithLegacyPlaceholders()}, opts...)...)
	if err != nil {
		t.Fatalf("Anonymize(%q) : %v", text, err)
	}
	return res
}

// placeholderOf retourne le placeholder de la forme surface dans res.
func placeholderOf(t *testing.T, res *Result, surface string) string {
	t.Helper()
	ph := res.OriginalToPlaceholder[surface]
	if ph == "" {
		t.Fatalf("aucun placeholder pour %q dans %v", surface, res.OriginalToPlaceholder)
	}
	return ph
}

func TestMergeNames_SurnameJoinsFullName(t *testing.T) {
	text := "Erwan Kerjean a livré. Kerjean a payé, KERJEAN aussi, kerjean encore. Erwan a signé."
	rec := names("Erwan Kerjean", "Kerjean", "KERJEAN", "kerjean", "Erwan")
	res := anonymizeWith(t, mergeConfig(), rec, text)

	full := placeholderOf(t, res, "Erwan Kerjean")
	for _, v := range []string{"Kerjean", "KERJEAN", "kerjean"} {
		if got := placeholderOf(t, res, v); got != full {
			t.Errorf("%q : %s, want %s (celui de « Erwan Kerjean »)", v, got, full)
		}
	}
	// Par défaut, le prénom seul n'est pas rapproché.
	if got := placeholderOf(t, res, "Erwan"); got == full {
		t.Errorf("« Erwan » rapproché sans MergeFirstNames")
	}
	if res.Mapping[full] != "Erwan Kerjean" {
		t.Errorf("mapping[%s] = %q, want le nom complet", full, res.Mapping[full])
	}
	want := "[PERSON_1] a livré. [PERSON_1] a payé, [PERSON_1] aussi, [PERSON_1] encore. [PERSON_2] a signé."
	if res.Text != want {
		t.Errorf("texte\n got: %q\nwant: %q", res.Text, want)
	}
}

func TestMergeNames_FirstNameWithOption(t *testing.T) {
	cfg := mergeConfig()
	cfg.MergeFirstNames = true
	res := anonymizeWith(t, cfg, names("Erwan Kerjean", "Erwan", "Kerjean"), "Erwan Kerjean, Kerjean, Erwan.")
	if res.Text != "[PERSON_1], [PERSON_1], [PERSON_1]." {
		t.Errorf("got %q", res.Text)
	}
}

func TestMergeNames_FirstNameOptionAloneHasNoEffect(t *testing.T) {
	cfg := mergeConfig()
	cfg.MergeNameVariants = false
	cfg.MergeFirstNames = true
	res := anonymizeWith(t, cfg, names("Erwan Kerjean", "Erwan", "Kerjean"), "Erwan Kerjean, Kerjean, Erwan.")
	if res.Text != "[PERSON_1], [PERSON_2], [PERSON_3]." {
		t.Errorf("got %q", res.Text)
	}
}

// Le nom seul arrive avant le nom complet, dans le même texte : rapproché, et
// numéroté à sa première mention, sans réordonner l'attribution.
func TestMergeNames_VariantBeforeFullName(t *testing.T) {
	res := anonymizeWith(t, mergeConfig(), names("Erwan Kerjean", "Kerjean", "Marie Le Goff"),
		"Kerjean a payé. Marie Le Goff a vu Erwan Kerjean.")
	if want := "[PERSON_1] a payé. [PERSON_2] a vu [PERSON_1]."; res.Text != want {
		t.Errorf("got %q, want %q", res.Text, want)
	}
	if res.Mapping["[PERSON_1]"] != "Erwan Kerjean" {
		t.Errorf("mapping = %v", res.Mapping)
	}
}

func TestMergeNames_HomonymsAreNeverMerged(t *testing.T) {
	res := anonymizeWith(t, mergeConfig(), names("Erwan Kerjean", "Anne Kerjean", "Kerjean"),
		"Erwan Kerjean et Anne Kerjean. Kerjean a payé.")
	if want := "[PERSON_1] et [PERSON_2]. [PERSON_3] a payé."; res.Text != want {
		t.Errorf("got %q, want %q", res.Text, want)
	}
}

// Un prénom d'une personne qui est le nom d'une autre rend le mot ambigu, même
// sans MergeFirstNames.
func TestMergeNames_WordUsedAsFirstAndLastNameIsAmbiguous(t *testing.T) {
	res := anonymizeWith(t, mergeConfig(), names("Paul Martin", "Martin Dupont", "Martin"),
		"Paul Martin et Martin Dupont. Martin a payé.")
	if want := "[PERSON_1] et [PERSON_2]. [PERSON_3] a payé."; res.Text != want {
		t.Errorf("got %q, want %q", res.Text, want)
	}
}

// Non-régression : un texte sans variante rend exactement le même texte avec
// ou sans l'option, numérotation comprise.
func TestMergeNames_NoVariantIsUnchanged(t *testing.T) {
	text := "Marie a écrit à Jean Dupont, puis Jean Dupont à Marie."
	rec := names("Marie", "Jean Dupont")
	off := mergeConfig()
	off.MergeNameVariants = false
	a := anonymizeWith(t, off, rec, text)
	b := anonymizeWith(t, mergeConfig(), rec, text)
	if a.Text != b.Text {
		t.Errorf("sortie changée par l'option\n off: %q\n  on: %q", a.Text, b.Text)
	}
	if a.Text != "[PERSON_1] a écrit à [PERSON_2], puis [PERSON_2] à [PERSON_1]." {
		t.Errorf("got %q", a.Text)
	}
}

func TestMergeNames_RequiresConsistentMap(t *testing.T) {
	cfg := mergeConfig()
	cfg.ConsistentMap = false
	res := anonymizeWith(t, cfg, names("Erwan Kerjean", "Kerjean"), "Erwan Kerjean, Kerjean.")
	if res.Text != "[PERSON_1], [PERSON_2]." {
		t.Errorf("got %q", res.Text)
	}
}

// Hash et Redact : comportement inchangé par l'option.
func TestMergeNames_HashAndRedactUnchanged(t *testing.T) {
	text := "Erwan Kerjean, Kerjean."
	rec := names("Erwan Kerjean", "Kerjean")
	key := HashKey(strings.Repeat("k", 32))
	for _, strategy := range []Strategy{Hash, Redact} {
		on := mergeConfig()
		on.Strategy = strategy
		off := on
		off.MergeNameVariants = false
		a := anonymizeWith(t, off, rec, text, WithHashKey(key))
		b := anonymizeWith(t, on, rec, text, WithHashKey(key))
		if strategy == Hash && a.Text != b.Text {
			t.Errorf("Hash : sortie changée par l'option\n off: %q\n  on: %q", a.Text, b.Text)
		}
		if strategy == Hash && a.OriginalToPlaceholder["Kerjean"] == a.OriginalToPlaceholder["Erwan Kerjean"] {
			t.Errorf("Hash : variante rapprochée")
		}
		if strategy == Redact && (len(b.Mapping) != 0 || strings.Contains(b.Text, "Kerjean")) {
			t.Errorf("Redact : %q, mapping %v", b.Text, b.Mapping)
		}
	}
}

// Une forme de secret réversible n'est jamais rapprochée d'un nom complet :
// elle garde le placeholder du secret.
func TestMergeNames_SecretSurfaceIsNeverMerged(t *testing.T) {
	text := "Erwan Kerjean. Kerjean. Kerjean."
	first := strings.Index(text, "Kerjean.")
	second := strings.LastIndex(text, "Kerjean")
	rec := &mockRecognizer{entities: []ner.Entity{
		{Text: "Erwan Kerjean", Type: ner.TypePER, Start: 0, End: 13, Confidence: 1},
		{Text: "Kerjean", Type: ner.TypeSecret, Start: first, End: first + 7, Confidence: 1},
		{Text: "Kerjean", Type: ner.TypePER, Start: second, End: second + 7, Confidence: 1},
	}}
	res := anonymizeWith(t, mergeConfig(), rec, text, WithReversibleSecrets())
	full := placeholderOf(t, res, "Erwan Kerjean")
	if got := placeholderOf(t, res, "Kerjean"); got == full {
		t.Fatalf("la forme d'un secret a pris le placeholder du nom complet")
	}
	if res.Mapping[full] != "Erwan Kerjean" || res.Mapping[placeholderOf(t, res, "Kerjean")] != "Kerjean" {
		t.Errorf("mapping = %v", res.Mapping)
	}
}

// Le nom complet dans un segment, le nom seul dans le suivant.
func TestMergeNames_AcrossSegments(t *testing.T) {
	rec := names("Erwan Kerjean", "Kerjean")
	sess := NewSession()
	a := anonymizeWith(t, mergeConfig(), rec, "| Erwan Kerjean | 1 840,00 € |", WithSession(sess))
	b := anonymizeWith(t, mergeConfig(), rec, "Combien a payé Kerjean ?", WithSession(sess))
	full := placeholderOf(t, a, "Erwan Kerjean")
	if got := placeholderOf(t, b, "Kerjean"); got != full {
		t.Errorf("Kerjean : %s, want %s", got, full)
	}
	// Le mapping de l'appel suffit à restituer la réponse.
	back, err := Deanonymize("Réponse : "+full+" a payé.", b.Mapping)
	if err != nil || back != "Réponse : Erwan Kerjean a payé." {
		t.Errorf("Deanonymize = %q, %v", back, err)
	}
}

// Limite documentée : le nom seul vu avant le nom complet, dans un segment
// précédent, garde son placeholder. L'amorçage (PrimeNames) la lève.
func TestMergeNames_VariantInEarlierSegment(t *testing.T) {
	rec := names("Erwan Kerjean", "Kerjean")
	segments := []string{"Combien a payé Kerjean ?", "| Erwan Kerjean | 1 840,00 € |"}

	sess := NewSession()
	a := anonymizeWith(t, mergeConfig(), rec, segments[0], WithSession(sess))
	b := anonymizeWith(t, mergeConfig(), rec, segments[1], WithSession(sess))
	if placeholderOf(t, a, "Kerjean") == placeholderOf(t, b, "Erwan Kerjean") {
		t.Errorf("sans amorçage, le nom seul du segment précédent ne peut pas être rapproché")
	}

	primed := NewSession()
	anon := New(rec, mergeConfig())
	for _, seg := range segments {
		ents, err := anon.Detect(context.Background(), seg)
		if err != nil {
			t.Fatal(err)
		}
		if err := primed.PrimeNames(ents); err != nil {
			t.Fatal(err)
		}
	}
	a = anonymizeWith(t, mergeConfig(), rec, segments[0], WithSession(primed))
	b = anonymizeWith(t, mergeConfig(), rec, segments[1], WithSession(primed))
	if placeholderOf(t, a, "Kerjean") != placeholderOf(t, b, "Erwan Kerjean") {
		t.Errorf("avec amorçage : %s et %s", placeholderOf(t, a, "Kerjean"), placeholderOf(t, b, "Erwan Kerjean"))
	}
	if a.Mapping[placeholderOf(t, a, "Kerjean")] != "Erwan Kerjean" {
		t.Errorf("mapping du premier segment = %v", a.Mapping)
	}
}

// Un homonyme arrivé plus tard défait le rapprochement pour la suite.
func TestMergeNames_LaterHomonymMakesWordAmbiguous(t *testing.T) {
	rec := names("Erwan Kerjean", "Anne Kerjean", "Kerjean")
	sess := NewSession()
	anonymizeWith(t, mergeConfig(), rec, "Erwan Kerjean.", WithSession(sess))
	b := anonymizeWith(t, mergeConfig(), rec, "Kerjean.", WithSession(sess))
	anonymizeWith(t, mergeConfig(), rec, "Anne Kerjean.", WithSession(sess))
	d := anonymizeWith(t, mergeConfig(), rec, "Kerjean.", WithSession(sess))
	if placeholderOf(t, d, "Kerjean") == placeholderOf(t, b, "Kerjean") {
		t.Errorf("Kerjean toujours rapproché d'Erwan Kerjean après l'arrivée d'Anne Kerjean")
	}
}

// Session sérialisée puis restaurée entre deux segments : le rapprochement
// tient, et l'état est en version 3.
func TestMergeNames_SessionStateRoundTrip(t *testing.T) {
	rec := names("Erwan Kerjean", "Anne Kerjean", "Kerjean")
	sess := NewSession()
	a := anonymizeWith(t, mergeConfig(), rec, "Erwan Kerjean.", WithSession(sess))
	restored := roundTripState(t, sess)
	b := anonymizeWith(t, mergeConfig(), rec, "Kerjean.", WithSession(restored))
	if placeholderOf(t, b, "Kerjean") != placeholderOf(t, a, "Erwan Kerjean") {
		t.Fatalf("rapprochement perdu après restauration")
	}

	// La variante n'entre pas au cache d'une session restaurée : un homonyme
	// arrivé ensuite peut encore défaire le rapprochement.
	again := roundTripState(t, restored)
	if _, ok := again.consistentCache["kerjean"]; ok {
		t.Errorf("la variante est entrée au cache de la session restaurée")
	}
	anonymizeWith(t, mergeConfig(), rec, "Anne Kerjean.", WithSession(again))
	d := anonymizeWith(t, mergeConfig(), rec, "Kerjean.", WithSession(again))
	if placeholderOf(t, d, "Kerjean") == placeholderOf(t, a, "Erwan Kerjean") {
		t.Errorf("homonyme ignoré après restauration")
	}
}

func roundTripState(t *testing.T, s *Session) *Session {
	t.Helper()
	st := s.State()
	if len(st.Names) > 0 && st.Version != 3 {
		t.Errorf("état avec noms en version %d, want 3", st.Version)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back SessionState
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	restored, err := NewSessionFromState(back)
	if err != nil {
		t.Fatal(err)
	}
	return restored
}

// Un état sans nom garde sa version d'avant (1, ou 2 avec des secrets), et un
// état de version 2 se restaure toujours.
func TestMergeNames_StateVersionStaysMinimal(t *testing.T) {
	sess := NewSession()
	anonymizeWith(t, mergeConfig(), names("Kerjean"), "Kerjean.", WithSession(sess))
	if v := sess.State().Version; v != 1 {
		t.Errorf("version %d, want 1", v)
	}
	if _, err := NewSessionFromState(SessionState{Version: 2, Mapping: map[string]string{"[PERSON_1]": "Kerjean"},
		OriginalToPlaceholder: map[string]string{"Kerjean": "[PERSON_1]"}}); err != nil {
		t.Errorf("état v2 refusé : %v", err)
	}
}

// Avec WithIndexKey, l'index de la variante est celui de son nom complet,
// stable d'un appel à l'autre.
func TestMergeNames_IndexKey(t *testing.T) {
	key := WithIndexKey(HashKey(strings.Repeat("i", 32)))
	rec := names("Erwan Kerjean", "Kerjean")
	alone := anonymizeWith(t, mergeConfig(), rec, "Erwan Kerjean.", key)
	both := anonymizeWith(t, mergeConfig(), rec, "Kerjean, puis Erwan Kerjean.", key)
	again := anonymizeWith(t, mergeConfig(), rec, "Kerjean, puis Erwan Kerjean.", key)
	want := placeholderOf(t, alone, "Erwan Kerjean")
	for _, res := range []*Result{both, again} {
		if placeholderOf(t, res, "Kerjean") != want || placeholderOf(t, res, "Erwan Kerjean") != want {
			t.Errorf("index : %v, want %s partout", res.OriginalToPlaceholder, want)
		}
	}
}

// Restitution d'une réponse qui cite le placeholder : le nom complet, sans
// placeholder orphelin, passes par défaut et vérification stricte comprises.
func TestMergeNames_DeanonymizeAndStrictVerify(t *testing.T) {
	cfg := mergeConfig()
	cfg.Passes = nil
	rec := names("Erwan Kerjean", "Kerjean")
	res, err := New(rec, cfg).Anonymize(context.Background(), "Erwan Kerjean a livré. Combien a payé Kerjean ?", WithStrictVerification())
	if err != nil {
		t.Fatalf("Anonymize : %v", err)
	}
	ph := placeholderOf(t, res, "Kerjean")
	back, err := Deanonymize("C'est "+ph+" qui a payé.", res.Mapping)
	if err != nil || back != "C'est Erwan Kerjean qui a payé." {
		t.Errorf("Deanonymize = %q, %v", back, err)
	}
}

func TestMergeNames_CloseAndPrimeClosed(t *testing.T) {
	sess := NewSession()
	if err := sess.PrimeNames([]ner.Entity{{Text: "Erwan Kerjean", Type: ner.TypePER}}); err != nil {
		t.Fatal(err)
	}
	sess.Close()
	if sess.names != nil {
		t.Errorf("Close() doit vider la table des noms")
	}
	if err := sess.PrimeNames(nil); !errors.Is(err, ErrSessionClosed) {
		t.Errorf("PrimeNames sur session fermée : %v", err)
	}
}

// Les types venus d'un autre détecteur n'entrent pas dans le rapprochement.
func TestMergeNames_OnlyPER(t *testing.T) {
	rec := &surfaceRecognizer{surfaces: map[string]ner.EntityType{
		"Menuiserie Kerjean": ner.TypeORG, "Kerjean": ner.TypePER,
	}}
	res := anonymizeWith(t, mergeConfig(), rec, "Menuiserie Kerjean. Kerjean.")
	if res.Text != "[ORGANIZATION_1]. [PERSON_1]." {
		t.Errorf("got %q", res.Text)
	}
}

// ConsistencyPass : un nom complet cité deux fois rattache encore son nom
// seul non détecté (l'ancien comptage par mention l'en empêchait).
func TestConsistencyPass_RepeatedFullNameStillCoversSurname(t *testing.T) {
	text := "Erwan Kerjean, puis Erwan Kerjean. Kerjean a payé."
	cfg := Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{ConsistencyPass()}}
	res := anonymizeWith(t, cfg, names("Erwan Kerjean"), text)
	if want := "[PERSON_1], puis [PERSON_1]. [PERSON_1] a payé."; res.Text != want {
		t.Errorf("got %q, want %q", res.Text, want)
	}
}

// ConsistencyPass : un nom complet non détecté est remplacé d'un seul
// placeholder, pas mot par mot.
func TestConsistencyPass_MissedFullNameIsOnePlaceholder(t *testing.T) {
	text := "Jean Dupont écrit. Plus tard, Jean Dupont répond."
	cfg := Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{ConsistencyPass()}}
	rec := &mockRecognizer{entities: []ner.Entity{{Text: "Jean Dupont", Type: ner.TypePER, Start: 0, End: 11, Confidence: 1}}}
	res := anonymizeWith(t, cfg, rec, text)
	if want := "[PERSON_1] écrit. Plus tard, [PERSON_1] répond."; res.Text != want {
		t.Errorf("got %q, want %q", res.Text, want)
	}
}

// FuzzMergeNames : avec le rapprochement des noms et les passes par défaut,
// l'anonymisation ne panique pas, la vérification stricte ne trouve aucune
// fuite, et la restitution ne laisse aucun placeholder.
func FuzzMergeNames(f *testing.F) {
	for _, seed := range []string{
		"Erwan Kerjean, Kerjean, KERJEAN, Erwan.",
		"Kerjean a payé. Anne Kerjean et Erwan Kerjean.",
		"| Erwan Kerjean\t| Kerjean |\nKerjean Kerjean",
		"Erwan Kerjean Kerjean Erwan Kerjean",
		"kerjean⟦PERSON_1_abc⟧Kerjean",
	} {
		f.Add(seed)
	}
	cfg := mergeConfig()
	cfg.Passes = nil
	cfg.MergeFirstNames = true
	anon := New(names("Erwan Kerjean", "Anne Kerjean", "Kerjean", "KERJEAN", "Erwan"), cfg)

	f.Fuzz(func(t *testing.T, input string) {
		// Un encodage corrompu est une fuite pour la vérification stricte, sans
		// rapport avec le rapprochement.
		if !utf8.ValidString(input) {
			return
		}
		sess := NewSession()
		for _, seg := range strings.SplitN(input, "\n", 3) {
			res, err := anon.Anonymize(context.Background(), seg, WithSession(sess), WithStrictVerification())
			if err != nil {
				// Seule une forme de nom restée en clair met en cause le
				// rapprochement ; les expressions régulières de la vérification
				// voient des identifiants que ce détecteur de test ignore.
				var verr *VerificationError
				if errors.As(err, &verr) && verr.Report.CountByKind()[LeakKnownEntity] > 0 {
					t.Fatalf("fuite sur %q : %v", seg, err)
				}
				return
			}
			if _, err := Deanonymize(res.Text, res.Mapping); err != nil {
				t.Fatalf("Deanonymize(%q) : %v", res.Text, err)
			}
		}
	})
}
