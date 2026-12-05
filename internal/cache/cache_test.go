package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/louis49/purgatorius/internal/imap"
)

func ouvrirTest(t *testing.T) *Cache {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dossier avec espace", "cache.db")
	c, err := OuvrirChemin(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Fermer() })
	// Droits Unix : sous Windows, Go les rapporte toujours en 0666 ; le fichier
	// y est protege par les ACL du profil de l'utilisateur.
	if st, err := os.Stat(p); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("droits de la base : %v %v", st.Mode().Perm(), err)
	}
	return c
}

func msg(uid uint32, de string, taille int64) imap.Message {
	return imap.Message{UID: uid, Taille: taille, Date: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), De: de, Objet: "RE: Facture 2024-03",
		Pieces: []imap.Piece{{Type: "pdf", Taille: 300}, {Type: "image", Taille: 50, Inline: true}}}
}

func TestEnregistrerEtResumer(t *testing.T) {
	c := ouvrirTest(t)
	if err := enregistrer(c, []imap.Message{msg(1, "a@news.marque.fr", 1000), msg(2, "b@marque.fr", 500), msg(3, "c@webmail.example", 10)}); err != nil {
		t.Fatal(err)
	}
	// Reecriture du meme UID : remplace, ne duplique pas.
	if err := enregistrer(c, []imap.Message{msg(3, "c@webmail.example", 20)}); err != nil {
		t.Fatal(err)
	}
	r, err := c.Resumer()
	if err != nil || r.Messages != 3 || r.Taille != 1520 || r.Domaines != 2 || r.Expediteurs != 3 {
		t.Fatalf("resume : %+v %v", r, err)
	}
	if local(t, c, 3) != 3 {
		t.Fatal("la reecriture d'un message a change son identifiant local")
	}
	var n int
	c.db.QueryRow("SELECT COUNT(*) FROM pieces").Scan(&n)
	if n != 6 {
		t.Fatalf("pieces : %d, attendu 6", n)
	}
	var pj int64
	var norm string
	c.db.QueryRow("SELECT pj_taille, objet_norm FROM messages WHERE uid = 1").Scan(&pj, &norm)
	if pj != 300 || norm != "facture #-#" {
		t.Fatalf("pj_taille %d (attendu 300, inline exclu), objet_norm %q", pj, norm)
	}
	if err := c.Supprimer("INBOX", []uint32{2}); err != nil {
		t.Fatal(err)
	}
	c.db.QueryRow("SELECT COUNT(*) FROM pieces").Scan(&n)
	if n != 4 {
		t.Fatalf("suppression en cascade des pieces : %d", n)
	}
	uids, _ := c.UIDs("INBOX")
	if len(uids) != 2 || !uids[1] || !uids[3] {
		t.Fatalf("UIDs : %v", uids)
	}
}

// Meme UID dans deux dossiers : deux messages distincts, d'identifiants
// stables differents ; vider un dossier ne touche pas l'autre.
func TestDossiersEtMeta(t *testing.T) {
	c := ouvrirTest(t)
	enregistrer(c, []imap.Message{msg(1, "a@x.example", 1), msg(2, "b@x.example", 1)})
	c.Enregistrer(envoyes, []imap.Message{msg(1, "moi@x.example", 5)})
	if r, _ := c.Resumer(); r.Messages != 3 || r.Dossiers != 2 {
		t.Fatalf("resume : %+v", r)
	}
	if Ident("INBOX", 1, 1) == Ident("Sent", 1, 1) || Ident("INBOX", 1, 1) == Ident("INBOX", 2, 1) || Ident("INBOX", 1, 1) != Ident("INBOX", 1, 1) {
		t.Fatal("identifiants stables mal derives")
	}
	if err := c.ViderDossier("Sent"); err != nil {
		t.Fatal(err)
	}
	if d, _ := c.Dossiers(); len(d) != 1 || d[0] != "INBOX" {
		t.Fatalf("dossiers en cache : %v", d)
	}
	if v, _ := c.Meta("uidvalidity:INBOX"); v != "" {
		t.Fatalf("meta absente : %q", v)
	}
	c.EcrireMeta("uidvalidity:INBOX", "11")
	c.EcrireMeta("uidvalidity:INBOX", "12")
	if v, _ := c.Meta("uidvalidity:INBOX"); v != "12" {
		t.Fatalf("meta : %q", v)
	}
}

func TestReouvertureSansMigrationRejouee(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.db")
	c, err := OuvrirChemin(p)
	if err != nil {
		t.Fatal(err)
	}
	enregistrer(c, []imap.Message{msg(1, "a@x.example", 1)})
	c.Fermer()
	c, err = OuvrirChemin(p)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Fermer()
	if r, _ := c.Resumer(); r.Messages != 1 {
		t.Fatalf("donnees perdues a la reouverture : %+v", r)
	}
}

func TestDomaines(t *testing.T) {
	for adr, att := range map[string][2]string{
		"x@news.marque.fr": {"news.marque.fr", "marque.fr"},
		"x@a.b.gouv.fr":    {"a.b.gouv.fr", "b.gouv.fr"},
		"x@bbc.co.uk":      {"bbc.co.uk", "bbc.co.uk"},
		"x@mail.bbc.co.uk": {"mail.bbc.co.uk", "bbc.co.uk"},
		"sans-arobase":     {"", ""},
	} {
		h, d := Domaines(adr)
		if h != att[0] || d != att[1] {
			t.Errorf("%s : %q %q, attendu %q", adr, h, d, att)
		}
	}
}
