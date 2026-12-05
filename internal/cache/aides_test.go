package cache

import (
	"testing"

	"github.com/louis49/purgatorius/internal/imap"
)

// Places des tests : INBOX et dossier des envoyes.
var (
	inbox   = Place{Dossier: "INBOX", Validite: 1, Boite: "recu"}
	envoyes = Place{Dossier: "Sent", Validite: 1, Boite: "envoye"}
)

// enregistrer range des messages dans INBOX. Dans un cache neuf, les
// identifiants locaux suivent l'ordre d'insertion (1, 2, 3...).
func enregistrer(c *Cache, msgs []imap.Message) error { return c.Enregistrer(inbox, msgs) }

// local : identifiant local d'un message d'INBOX, par son UID serveur.
func local(t *testing.T, c *Cache, uid uint32) uint32 {
	t.Helper()
	var u uint32
	if err := c.db.QueryRow("SELECT uid FROM messages WHERE dossier = 'INBOX' AND uid_imap = ?", uid).Scan(&u); err != nil {
		t.Fatalf("UID %d : %v", uid, err)
	}
	return u
}
