package synchro

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/louis49/purgatorius/internal/cache"
	"github.com/louis49/purgatorius/internal/imap"
	"github.com/louis49/purgatorius/internal/imap/imaptest"
)

// corbeille : met le Purgatoire a la corbeille contre la fausse boite.
func corbeille(t *testing.T, c *cache.Cache, b *imaptest.Boite, attendu int) (BilanCorbeille, error) {
	t.Helper()
	opt := Options{Identifiant: "moi@example.invalid", MotDePasse: "x",
		Connecter: func(context.Context) (*imap.Client, error) { return b.Connecter(t), nil }}
	return MettreALaCorbeille(context.Background(), c, opt, attendu, nil)
}

// synchronise : boite de test synchronisee, messages envoyes au Purgatoire
// (UID 5 : dossier Sent ; autres : INBOX).
func synchronise(t *testing.T, uids ...uint32) (*imaptest.Boite, *cache.Cache) {
	t.Helper()
	b, c := boiteTest(), cacheTest(t)
	if _, err := lancer(t, c, b, Options{}); err != nil {
		t.Fatal(err)
	}
	var locaux []uint32
	for _, u := range uids {
		d := "INBOX"
		if u == 5 {
			d = "Sent"
		}
		locaux = append(locaux, local(t, c, d, u))
	}
	if lot, err := c.EnvoyerPurgatoire(locaux); err != nil || lot.Nombre != len(uids) {
		t.Fatalf("envoi : %+v %v", lot, err)
	}
	return b, c
}

func uidsDe(ms []imaptest.Message) []uint32 {
	var out []uint32
	for _, m := range ms {
		out = append(out, m.UID)
	}
	slices.Sort(out)
	return out
}

func deplacements(b *imaptest.Boite) []string {
	var out []string
	for _, cmd := range b.Commandes() {
		if strings.HasPrefix(cmd, "UID MOVE") {
			out = append(out, cmd)
		}
	}
	return out
}

func etatPurgatoire(t *testing.T, c *cache.Cache) cache.EtatPurgatoire {
	t.Helper()
	e, err := c.EtatDuPurgatoire()
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// Le Purgatoire, et lui seul, part a la corbeille ; il sort du cache et du
// Purgatoire ; une synchro suivante ne le fait pas revenir.
func TestCorbeilleDeplaceLePurgatoire(t *testing.T) {
	b, c := synchronise(t, 2, 3, 5)
	bilan, err := corbeille(t, c, b, 3)
	if err != nil || bilan.Deplaces != 3 || bilan.Taille != 10000 || bilan.Absents != 0 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	if got := uidsDe(b.Corbeille); !slices.Equal(got, []uint32{1, 2, 3, 5}) {
		t.Fatalf("dans la corbeille : %v", got)
	}
	// Un MOVE par dossier, chacun apres SELECT du dossier.
	if d := deplacements(b); len(d) != 2 || d[0] != `UID MOVE 2:3 "`+imaptest.NomCorbeille+`"` || d[1] != `UID MOVE 5 "`+imaptest.NomCorbeille+`"` {
		t.Fatalf("deplacements : %q", d)
	}
	if e := etatPurgatoire(t, c); e.Nombre != 0 || e.TotalNombre != 2 {
		t.Fatalf("apres : %+v", e)
	}
	b.OublierCommandes() // la synchro, elle, doit rester en lecture seule
	if bilan, err := lancer(t, c, b, Options{}); err != nil || bilan.Total != 2 {
		t.Fatalf("synchro suivante : %+v %v", bilan, err)
	}
	if n := nombre(t, c); n != 2 {
		t.Fatalf("messages en cache : %d", n)
	}
}

// L'UID est verifie par la taille : s'il designe un autre message (ici
// remplace sans changement d'UIDVALIDITY, ce qu'un serveur conforme ne fait
// pas), ce message n'est pas touche et reste au Purgatoire.
func TestCorbeilleVerifieChaqueUID(t *testing.T) {
	b, c := synchronise(t, 2, 3)
	b.Messages[1].Taille = 1 // l'UID 2 designe autre chose
	bilan, err := corbeille(t, c, b, 2)
	if err != nil || bilan.Deplaces != 1 || bilan.Ecartes != 1 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	if got := uidsDe(b.Corbeille); !slices.Equal(got, []uint32{1, 3}) {
		t.Fatalf("dans la corbeille : %v", got)
	}
	if e := etatPurgatoire(t, c); e.Nombre != 1 {
		t.Fatalf("Purgatoire : %+v", e)
	}
}

// Sans MOVE : COPY, \Deleted puis UID EXPUNGE des seuls UID voulus ; un
// message marque \Deleted par un autre client n'est pas efface.
func TestCorbeilleSansMove(t *testing.T) {
	b, c := synchronise(t, 2)
	b.SansMove = true
	b.ModifierDans("INBOX", 3, func(m *imaptest.Message) {})
	bilan, err := corbeille(t, c, b, 1)
	if err != nil || bilan.Deplaces != 1 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	if got := uidsDe(b.DansDossier("INBOX")); !slices.Equal(got, []uint32{1, 3, 8}) {
		t.Fatalf("reste dans INBOX : %v", got)
	}
	var expunge string
	for _, cmd := range b.Commandes() {
		if strings.HasPrefix(cmd, "UID EXPUNGE") || cmd == "EXPUNGE" {
			expunge = cmd
		}
	}
	if expunge != "UID EXPUNGE 2" {
		t.Fatalf("expunge : %q", expunge)
	}
}

// Un message deja parti de son dossier sort du Purgatoire sans commande ;
// les autres partent.
func TestCorbeilleMessageDejaParti(t *testing.T) {
	b, c := synchronise(t, 2, 5)
	b.Dossiers[0].Messages = nil
	bilan, err := corbeille(t, c, b, 2)
	if err != nil || bilan.Deplaces != 1 || bilan.Absents != 1 {
		t.Fatalf("bilan : %+v %v", bilan, err)
	}
	if e := etatPurgatoire(t, c); e.Nombre != 0 {
		t.Fatalf("Purgatoire : %+v", e)
	}
}

// Numerotation changee depuis la synchro : refus, rien n'est deplace dans
// ce dossier.
func TestCorbeilleRefuseUneAutreNumerotation(t *testing.T) {
	b, c := synchronise(t, 2)
	b.UIDValidity = 99
	if _, err := corbeille(t, c, b, 1); !errors.Is(err, ErrNumerotation) {
		t.Fatalf("erreur : %v", err)
	}
	if len(deplacements(b)) != 0 || len(b.Corbeille) != 1 { // 1 : deja dans la corbeille
		t.Fatal("messages deplaces malgre la numerotation changee")
	}
	if e := etatPurgatoire(t, c); e.Nombre != 1 {
		t.Fatalf("Purgatoire touche : %+v", e)
	}
}

// Le Purgatoire ne correspond plus a l'affichage : refus, sans connexion.
func TestCorbeilleRefuseUnEcart(t *testing.T) {
	b, c := synchronise(t, 2, 5)
	avant := len(b.Commandes())
	if _, err := corbeille(t, c, b, 3); !errors.Is(err, ErrEcartCorbeille) {
		t.Fatalf("erreur : %v", err)
	}
	if len(b.Commandes()) != avant {
		t.Fatal("connexion ouverte malgre l'ecart")
	}
}

// Coupure au deuxieme lot : le premier est sorti du cache et du Purgatoire,
// le second y reste ; une relance le termine.
func TestCorbeilleInterrompueReprend(t *testing.T) {
	avant := lotCorbeille
	lotCorbeille = 1
	defer func() { lotCorbeille = avant }()
	b, c := synchronise(t, 2, 5)
	b.CoupureMoveApres = 2
	if _, err := corbeille(t, c, b, 2); err == nil {
		t.Fatal("coupure non signalee")
	}
	if got := uidsDe(b.Corbeille); !slices.Equal(got, []uint32{1, 2}) {
		t.Fatalf("dans la corbeille : %v", got)
	}
	if e := etatPurgatoire(t, c); e.Nombre != 1 || e.TotalNombre != 4 {
		t.Fatalf("apres coupure : %+v", e)
	}
	b.CoupureMoveApres = 0
	if bilan, err := corbeille(t, c, b, 1); err != nil || bilan.Deplaces != 1 {
		t.Fatalf("relance : %+v %v", bilan, err)
	}
	if got := uidsDe(b.Corbeille); !slices.Equal(got, []uint32{1, 2, 5}) {
		t.Fatalf("dans la corbeille : %v", got)
	}
}
