package synchro

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/louis49/purgatorius/internal/cache"
	"github.com/louis49/purgatorius/internal/imap"
	"github.com/louis49/purgatorius/internal/imap/imaptest"
)

// boiteTest : INBOX (UIDVALIDITY 7, UID 1, 2, 3 et 8, compteurs 10 a 14),
// dossier Sent (\Sent, UIDVALIDITY 3, UID 5) et dossier Archives vide ; plus
// la corbeille, jamais lue.
func boiteTest() *imaptest.Boite {
	j := func(jour int) time.Time { return time.Date(2024, 3, jour, 10, 0, 0, 0, time.UTC) }
	return &imaptest.Boite{
		UIDValidity: 7,
		Messages: []imaptest.Message{
			{UID: 1, Taille: 1000, Date: j(1), Lu: true, De: "Alice <alice@x.example>", Objet: "un", ModSeq: 10},
			{UID: 2, Taille: 2000, Date: j(2), De: "promo@y.example", Objet: "deux", ModSeq: 11},
			{UID: 3, Taille: 3000, Date: j(3), De: "bob@x.example", Objet: "trois", ModSeq: 12},
			{UID: 8, Taille: 8000, Date: j(8), De: "carl@z.example", Objet: "huit", ModSeq: 14},
		},
		Dossiers: []*imaptest.Dossier{
			{Nom: "Sent", Attributs: []string{`\Sent`}, UIDValidity: 3, Messages: []imaptest.Message{
				{UID: 5, Taille: 5000, Date: j(5), Lu: true, De: "moi@example.invalid", Objet: "cinq", ModSeq: 13},
			}},
			{Nom: "Archives", UIDValidity: 4},
		},
		Corbeille: []imaptest.Message{{UID: 1, Taille: 99, De: "vieux@x.example", Objet: "deja jete"}},
	}
}

func cacheTest(t *testing.T) *cache.Cache {
	t.Helper()
	c, err := cache.OuvrirChemin(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Fermer() })
	return c
}

// lancer : une synchro complete contre la fausse boite (lots de 2), puis
// verification que rien n'a pu modifier la boite.
func lancer(t *testing.T, c *cache.Cache, b *imaptest.Boite, opt Options) (Bilan, error) {
	t.Helper()
	opt.Identifiant, opt.MotDePasse, opt.Lot = "moi@example.invalid", "x", 2
	opt.Connecter = func(context.Context) (*imap.Client, error) { return b.Connecter(t), nil }
	bilan, err := Lancer(context.Background(), c, opt, nil)
	b.VerifierLectureSeule(t)
	return bilan, err
}

func nombre(t *testing.T, c *cache.Cache) int {
	t.Helper()
	r, err := c.Resumer()
	if err != nil {
		t.Fatal(err)
	}
	return r.Messages
}

// local : identifiant local du message a cette place (echec si absent).
func local(t *testing.T, c *cache.Cache, dossier string, uid uint32) uint32 {
	t.Helper()
	u, err := c.Local(dossier, uid)
	if err != nil || u == 0 {
		t.Fatalf("%s/%d absent du cache : %v", dossier, uid, err)
	}
	return u
}

func TestSynchroComplete(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	bilan, err := lancer(t, c, b, Options{})
	if err != nil || bilan.Lus != 5 || bilan.Total != 5 || bilan.Dossiers != 3 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	if n := nombre(t, c); n != 5 {
		t.Fatalf("messages en cache (corbeille exclue) : %d", n)
	}
	n, err := c.Carte(cache.RequeteCarte{Axes: []string{"dossier"}, Metrique: "nombre"})
	if err != nil || len(n.Noeuds) != 2 || n.Noeuds[0].Cle != "INBOX" || n.Noeuds[0].Nombre != 4 || n.Noeuds[1].Cle != "Sent" {
		t.Fatalf("carte par dossier : %+v %v", n.Noeuds, err)
	}
	l, _ := c.Lignes([]uint32{local(t, c, "Sent", 5)})
	if len(l) != 1 || l[0].Boite != "envoye" {
		t.Fatalf("boite du dossier \\Sent : %+v", l)
	}
	if m, _ := c.Meta("highestmodseq:INBOX"); m != "14" {
		t.Fatalf("compteur CONDSTORE enregistre : %q", m)
	}
	// Une seconde synchro sans changement ne relit rien.
	if bilan, err = lancer(t, c, b, Options{}); err != nil || bilan.Lus != 0 || bilan.Actualises != 0 {
		t.Fatalf("seconde synchro : %+v %v", bilan, err)
	}
}

// Sans SPECIAL-USE, les dossiers speciaux sont reconnus a leur nom : la
// corbeille n'est pas lue, Sent donne des envoyes.
func TestSynchroSansSpecialUse(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	b.SansSpecialUse = true
	if bilan, err := lancer(t, c, b, Options{}); err != nil || bilan.Lus != 5 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	l, _ := c.Lignes([]uint32{local(t, c, "Sent", 5)})
	if len(l) != 1 || l[0].Boite != "envoye" {
		t.Fatalf("boite deduite du nom : %+v", l)
	}
}

// Coupure au milieu : ce qui est lu reste, la reprise lit le reste.
func TestSynchroRepriseApresCoupure(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	b.CoupureApres = 2 // le second lot d'INBOX
	if _, err := lancer(t, c, b, Options{}); err == nil {
		t.Fatal("coupure non signalee")
	}
	if n := nombre(t, c); n != 2 {
		t.Fatalf("messages lus avant la coupure : %d", n)
	}
	// Pendant la coupure, un message deja lu (8, le plus recent) change.
	b.Modifier(8, func(m *imaptest.Message) { m.Lu = true })
	b.CoupureApres = 0
	bilan, err := lancer(t, c, b, Options{})
	if err != nil || bilan.Lus != 3 || bilan.Actualises != 1 {
		t.Fatalf("reprise : %+v %v", bilan, err)
	}
	l, _ := c.Lignes([]uint32{local(t, c, "INBOX", 8)})
	if len(l) != 1 || !l[0].Lu {
		t.Fatalf("drapeau rattrape apres reprise : %+v", l)
	}
}

// Un message lu ou passe en brouillon dans un autre client est rattrape,
// sans relire les en-tetes.
func TestSynchroRattrapeDrapeaux(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	b.Modifier(3, func(m *imaptest.Message) { m.Lu = true })
	b.Modifier(1, func(m *imaptest.Message) { m.Brouillon = true })
	avant := len(b.Commandes())
	bilan, err := lancer(t, c, b, Options{})
	if err != nil || bilan.Lus != 0 || bilan.Actualises != 2 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	session := strings.Join(b.Commandes()[avant:], "\n")
	if !strings.Contains(session, "(CHANGEDSINCE 14)") || strings.Contains(session, "RFC822.SIZE") {
		t.Fatalf("rattrapage attendu par CHANGEDSINCE seulement :\n%s", session)
	}
	l, err := c.Lignes([]uint32{local(t, c, "INBOX", 1), local(t, c, "INBOX", 3)})
	if err != nil || len(l) != 2 {
		t.Fatalf("lignes : %+v %v", l, err)
	}
	if l[0].Boite != "brouillon" || !l[1].Lu {
		t.Fatalf("drapeaux non rattrapes : %+v", l)
	}
	if m, _ := c.Meta("highestmodseq:INBOX"); m != "16" {
		t.Fatalf("compteur apres rattrapage : %q", m)
	}
}

// UIDVALIDITY d'un dossier changee. AvantVidage est appele avant de vider ;
// seul ce dossier est relu ; son entree du Purgatoire n'est pas reportee sur
// le message qui porte desormais l'UID (rien ne dit que c'est le meme), et
// tombe au nettoyage. Le Purgatoire des autres dossiers reste.
func TestSynchroUIDValidityChangee(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	if lot, err := c.EnvoyerPurgatoire([]uint32{local(t, c, "INBOX", 2), local(t, c, "Sent", 5)}); err != nil || lot.Nombre != 2 {
		t.Fatalf("envoi : %+v %v", lot, err)
	}
	b.UIDValidity = 8
	for i := range b.Messages {
		b.Messages[i].UID += 100
	}

	// AvantVidage en echec : rien n'est vide.
	refus := errors.New("registre illisible")
	if _, err := lancer(t, c, b, Options{AvantVidage: func() error { return refus }}); !errors.Is(err, refus) {
		t.Fatalf("erreur d'AvantVidage : %v", err)
	}
	if n := nombre(t, c); n != 5 {
		t.Fatalf("cache vide malgre l'echec : %d", n)
	}

	appels := 0
	bilan, err := lancer(t, c, b, Options{AvantVidage: func() error { appels++; return nil }})
	if err != nil || appels != 1 || bilan.Lus != 4 {
		t.Fatalf("relecture : appels=%d %+v %v", appels, bilan, err)
	}
	idx, err := c.IndexListe(cache.RequeteListe{Purgatoire: true, Tri: "date"})
	if err != nil || len(idx.UIDs) != 1 || idx.UIDs[0] != local(t, c, "Sent", 5) {
		t.Fatalf("Purgatoire apres renumerotation : %+v %v", idx, err)
	}
}

// Dossier supprime ou renomme sur le serveur : retire du cache.
func TestSynchroDossierDisparu(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	b.Dossiers[0].Nom = "Envoyés"
	bilan, err := lancer(t, c, b, Options{})
	if err != nil || bilan.Lus != 1 || bilan.Supprimes != 1 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	if d, _ := c.Dossiers(); !slices.Equal(d, []string{"Envoyés", "INBOX"}) {
		t.Fatalf("dossiers en cache : %v", d)
	}
}

// De bout en bout : des reponses non sollicitees glissees dans les lots
// n'abiment pas le cache.
func TestSynchroIgnoreLesFetchNonSollicites(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	b.Intrus = "* 1 FETCH (UID 1 FLAGS () MODSEQ (40))\r\n* 4 FETCH (FLAGS (\\Seen))"
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	l, err := c.Lignes([]uint32{local(t, c, "INBOX", 1)})
	if err != nil || len(l) != 1 || l[0].Taille != 1000 || l[0].Objet != "un" || !l[0].Lu {
		t.Fatalf("message 1 abime : %+v %v", l, err)
	}
	if n := nombre(t, c); n != 5 {
		t.Fatalf("messages en cache : %d", n)
	}
}

// Un message du Purgatoire supprime sur le serveur en sort a la synchro
// suivante : s'il revenait (restauration, nouvel UID), il ne serait plus au
// Purgatoire.
func TestSynchroNettoieLePurgatoire(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	c.EnvoyerPurgatoire([]uint32{local(t, c, "INBOX", 3)})
	trois := b.Messages[2]
	b.Messages = slices.Delete(b.Messages, 2, 3)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	trois.UID = 50
	b.Messages = append(b.Messages, trois)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	if idx, _ := c.IndexListe(cache.RequeteListe{Purgatoire: true, Tri: "date"}); len(idx.UIDs) != 0 {
		t.Fatalf("message revenu encore au Purgatoire : %+v", idx)
	}
}

// Un lot incomplet (le serveur omet un message demande) ne doit pas
// faire perdre son entree du Purgatoire : le nettoyage n'a lieu que si le
// cache contient tous les messages du serveur. Le message, relu ensuite, y
// est toujours.
func TestSynchroIncompleteNeNettoiePasLePurgatoire(t *testing.T) {
	b, c := boiteTest(), cacheTest(t)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	if lot, err := c.EnvoyerPurgatoire([]uint32{local(t, c, "INBOX", 2)}); err != nil || lot.Nombre != 1 {
		t.Fatalf("envoi : %+v %v", lot, err)
	}
	// Cache sans le message 2 (comme apres une recreation), que le serveur
	// omet a la relecture.
	if err := c.Supprimer("INBOX", []uint32{2}); err != nil {
		t.Fatal(err)
	}
	b.Omis = map[uint32]bool{2: true}
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	b.Omis = nil
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	idx, err := c.IndexListe(cache.RequeteListe{Purgatoire: true, Tri: "date"})
	if err != nil || len(idx.UIDs) != 1 || idx.UIDs[0] != local(t, c, "INBOX", 2) {
		t.Fatalf("Purgatoire apres relecture : %+v %v", idx, err)
	}
}

// Test de connexion : compte les messages des dossiers lus, sans rien
// ouvrir.
func TestTester(t *testing.T) {
	b := boiteTest()
	n, err := Tester(context.Background(), Options{Identifiant: "moi", MotDePasse: "x",
		Connecter: func(context.Context) (*imap.Client, error) { return b.Connecter(t), nil }})
	if err != nil || n != 5 {
		t.Fatalf("Tester : %d %v", n, err)
	}
	b.VerifierLectureSeule(t)
	for _, cmd := range b.Commandes() {
		if strings.HasPrefix(cmd, "EXAMINE") {
			t.Fatalf("dossier ouvert pendant le test : %q", cmd)
		}
	}
}
