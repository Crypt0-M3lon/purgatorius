package cache

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"regexp"
	"strings"

	"github.com/louis49/purgatorius/internal/imap"

	"golang.org/x/net/publicsuffix"
)

// Ident : identifiant stable d'un message, tire de sa place sur le serveur
// (dossier, UIDVALIDITY du dossier, UID). Il ne change pas quand le cache est
// recree, et change des que la place n'est plus garantie (UIDVALIDITY
// nouvelle, dossier renomme) : une entree du Purgatoire ne peut donc jamais
// designer un autre message. 63 bits (positif en SQLite), jamais 0.
func Ident(dossier string, validite, uid uint32) uint64 {
	h := fnv.New64a()
	h.Write([]byte(dossier))
	var b [9]byte
	b[0] = 0
	binary.BigEndian.PutUint32(b[1:5], validite)
	binary.BigEndian.PutUint32(b[5:9], uid)
	h.Write(b[:])
	v := h.Sum64() & (1<<63 - 1)
	if v == 0 {
		v = 1
	}
	return v
}

// Place : un dossier du serveur tel que la synchro le lit.
type Place struct {
	Dossier  string
	Validite uint32 // UIDVALIDITY
	Boite    string // recu / envoye / brouillon, d'apres l'usage du dossier
}

// Enregistrer insere ou remplace des messages d'un dossier, dans une seule
// transaction. Un message deja en cache a la meme place (dossier, UID) garde
// son identifiant local.
func (c *Cache) Enregistrer(pl Place, msgs []imap.Message) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	insMsg, err := tx.Prepare(`INSERT INTO messages
		(ident, dossier, uid_imap, taille, date, lu, expediteur, nom_expediteur, hote, domaine, objet, objet_norm, pj_taille, objet_illisible,
		 boite, destinataire)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(dossier, uid_imap) DO UPDATE SET
			ident = excluded.ident, taille = excluded.taille,
			date = excluded.date, lu = excluded.lu, expediteur = excluded.expediteur,
			nom_expediteur = excluded.nom_expediteur, hote = excluded.hote, domaine = excluded.domaine,
			objet = excluded.objet, objet_norm = excluded.objet_norm, pj_taille = excluded.pj_taille,
			objet_illisible = excluded.objet_illisible, boite = excluded.boite,
			destinataire = excluded.destinataire
		RETURNING uid`)
	if err != nil {
		return err
	}
	defer insMsg.Close()
	// Une requete qui ne se prepare pas renvoie une erreur (pas de pointeur
	// nil utilise plus loin : une panique arreterait toute l'application).
	var supPie, insPie, supDest, insDest *sql.Stmt
	for _, r := range []struct {
		st  **sql.Stmt
		sql string
	}{
		{&supPie, "DELETE FROM pieces WHERE uid = ?"},
		{&insPie, "INSERT INTO pieces(uid, rang, type, taille, inline) VALUES (?, ?, ?, ?, ?)"},
		{&supDest, "DELETE FROM destinataires WHERE uid = ?"},
		{&insDest, "INSERT INTO destinataires(uid, rang, adresse) VALUES (?, ?, ?)"},
	} {
		st, err := tx.Prepare(r.sql)
		if err != nil {
			return err
		}
		defer st.Close()
		*r.st = st
	}

	for _, m := range msgs {
		hote, domaine := Domaines(m.De)
		var pj int64
		for _, p := range m.Pieces {
			if !p.Inline {
				pj += p.Taille
			}
		}
		premier := ""
		if len(m.Destinataires) > 0 {
			premier = m.Destinataires[0]
		}
		var local int64
		if err := insMsg.QueryRow(int64(Ident(pl.Dossier, pl.Validite, m.UID)), pl.Dossier, m.UID, m.Taille, m.Date.Unix(), m.Lu,
			m.De, m.NomDe, hote, domaine, m.Objet, NormaliserObjet(m.Objet), pj, m.ObjetIllisible,
			Boite(pl.Boite, m.Brouillon), premier).Scan(&local); err != nil {
			return err
		}
		if err := ecrireDestinataires(supDest, insDest, local, m.Destinataires); err != nil {
			return err
		}
		if _, err := supPie.Exec(local); err != nil {
			return err
		}
		for i, p := range m.Pieces {
			if _, err := insPie.Exec(local, i, p.Type, p.Taille, p.Inline); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ActualiserDrapeaux met a jour lu et boite des messages d'un dossier deja en
// cache (rattrapage CONDSTORE : seuls UID et drapeaux sont lus). Les UID
// absents du cache sont ignores. Renvoie le nombre de messages mis a jour.
func (c *Cache) ActualiserDrapeaux(pl Place, msgs []imap.Message) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	tx, err := c.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	maj, err := tx.Prepare("UPDATE messages SET lu = ?, boite = ? WHERE dossier = ? AND uid_imap = ?")
	if err != nil {
		return 0, err
	}
	defer maj.Close()
	n := 0
	for _, m := range msgs {
		r, err := maj.Exec(m.Lu, Boite(pl.Boite, m.Brouillon), pl.Dossier, m.UID)
		if err != nil {
			return 0, err
		}
		if k, err := r.RowsAffected(); err != nil {
			return 0, err
		} else if k > 0 {
			n++
		}
	}
	return n, tx.Commit()
}

// Boite classe un message : brouillon (dossier des brouillons ou drapeau
// \Draft), sinon la boite de son dossier (envoye pour \Sent, recu sinon).
func Boite(boiteDossier string, brouillon bool) string {
	if brouillon {
		return "brouillon"
	}
	if boiteDossier == "" {
		return "recu"
	}
	return boiteDossier
}

func ecrireDestinataires(sup, ins *sql.Stmt, uid int64, adresses []string) error {
	if _, err := sup.Exec(uid); err != nil {
		return err
	}
	for i, a := range adresses {
		if _, err := ins.Exec(uid, i, a); err != nil {
			return err
		}
	}
	return nil
}

// UIDs renvoie l'ensemble des UID (serveur) du dossier presents dans le cache.
func (c *Cache) UIDs(dossier string) (map[uint32]bool, error) {
	rows, err := c.db.Query("SELECT uid_imap FROM messages WHERE dossier = ?", dossier)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uint32]bool{}
	for rows.Next() {
		var u uint32
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = true
	}
	return out, rows.Err()
}

// Dossiers renvoie les dossiers presents dans le cache.
func (c *Cache) Dossiers() ([]string, error) {
	return c.textes("SELECT DISTINCT dossier FROM messages ORDER BY dossier")
}

// Supprimer retire du cache des messages d'un dossier (supprimes cote
// serveur), designes par leur UID serveur.
func (c *Cache) Supprimer(dossier string, uids []uint32) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare("DELETE FROM messages WHERE dossier = ? AND uid_imap = ?")
	if err != nil {
		return err
	}
	defer st.Close()
	for _, u := range uids {
		if _, err := st.Exec(dossier, u); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ViderDossier efface les messages d'un dossier (UIDVALIDITY changee : ses
// UID ne designent plus les memes messages ; ou dossier disparu du serveur).
func (c *Cache) ViderDossier(dossier string) error {
	_, err := c.db.Exec("DELETE FROM messages WHERE dossier = ?", dossier)
	return err
}

// Vider efface tous les messages.
func (c *Cache) Vider() error {
	_, err := c.db.Exec("DELETE FROM messages")
	return err
}

// Resume : chiffres globaux du cache.
type Resume struct {
	Messages     int   `json:"messages"`
	Expediteurs  int   `json:"expediteurs"`
	Domaines     int   `json:"domaines"`
	Dossiers     int   `json:"dossiers"`
	Taille       int64 `json:"taille"`
	PremiereDate int64 `json:"premiereDate"` // secondes Unix
	DerniereDate int64 `json:"derniereDate"`
}

// Resumer calcule les chiffres globaux.
func (c *Cache) Resumer() (Resume, error) {
	var r Resume
	var premiere, derniere sql.NullInt64
	err := c.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(taille), 0), COUNT(DISTINCT expediteur), COUNT(DISTINCT domaine),
		COUNT(DISTINCT dossier), MIN(date), MAX(date) FROM messages`).
		Scan(&r.Messages, &r.Taille, &r.Expediteurs, &r.Domaines, &r.Dossiers, &premiere, &derniere)
	r.PremiereDate, r.DerniereDate = premiere.Int64, derniere.Int64
	return r, err
}

// Domaines renvoie l'hote d'une adresse et son domaine enregistrable
// (news.marque.fr -> marque.fr), d'apres la liste des suffixes publics.
func Domaines(adresse string) (hote, domaine string) {
	_, h, ok := strings.Cut(adresse, "@")
	if !ok || h == "" {
		return "", ""
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return h, d
	}
	return h, h
}

var (
	rePrefixe = regexp.MustCompile(`(?i)^\s*((re|fw|fwd|tr|aw|wg|rv|réf|ref)\s*(\[\d+\])?\s*:\s*)+`)
	reChiffre = regexp.MustCompile(`\d+`)
	reEspaces = regexp.MustCompile(`\s+`)
)

// NormaliserObjet : niveau 1 du regroupement par titre :
// prefixes de reponse et transfert retires, chiffres remplaces par #,
// minuscules, espaces reduits.
func NormaliserObjet(s string) string {
	s = strings.ToLower(rePrefixe.ReplaceAllString(s, ""))
	s = reChiffre.ReplaceAllString(s, "#")
	return strings.TrimSpace(reEspaces.ReplaceAllString(s, " "))
}

// Local renvoie l'identifiant local du message a cette place (0 si absent).
func (c *Cache) Local(dossier string, uid uint32) (uint32, error) {
	var u uint32
	err := c.db.QueryRow("SELECT uid FROM messages WHERE dossier = ? AND uid_imap = ?", dossier, uid).Scan(&u)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return u, err
}
