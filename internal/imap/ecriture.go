package imap

import (
	"errors"
	"strconv"
	"strings"
)

// Commandes qui modifient la boite : seule la mise a la corbeille les
// emploie (paquet synchro, MettreALaCorbeille). La synchro, elle, reste en
// lecture seule (Examiner, BODY.PEEK).

// Selectionner ouvre un dossier en lecture et ecriture (SELECT).
func (c *Client) Selectionner(nom string) (Etat, error) {
	var et Etat
	_, err := c.commande("SELECT "+citer(c.nomVersServeur(nom)), func(e []noeud) {
		if len(e) >= 2 && strings.EqualFold(e[1].s, "EXISTS") {
			et.Existe, _ = strconv.Atoi(e[0].s)
		}
		if len(e) >= 2 && estStatut(e[0].s) {
			if m := reUIDValidity.FindStringSubmatch(e[1].s); m != nil {
				v, _ := strconv.ParseUint(m[1], 10, 32)
				et.UIDValidity = uint32(v)
			}
		}
	})
	return et, err
}

// Tailles lit la taille (RFC822.SIZE) des messages d'UID dans ensemble, dans
// le dossier ouvert : UID -> taille. Les UID absents du dossier n'y sont pas.
// Sert a verifier, avant de deplacer, que l'UID designe toujours le message
// mis au Purgatoire.
func (c *Client) Tailles(ensemble string) (map[uint32]int64, error) {
	out := map[uint32]int64{}
	_, err := c.commande("UID FETCH "+ensemble+" (UID RFC822.SIZE)", func(e []noeud) {
		if len(e) >= 3 && strings.EqualFold(e[1].s, "FETCH") && e[2].genre == 'l' && porte(e[2].l, "UID", "RFC822.SIZE") {
			if m := analyserFetch(e[2].l, c.utf8); m.UID != 0 {
				out[m.UID] = m.Taille
			}
		}
	})
	return out, err
}

// Deplacer deplace les messages d'UID dans ensemble vers le dossier vers :
// UID MOVE (RFC 6851) si le serveur l'annonce, sinon UID COPY, drapeau
// \Deleted puis UID EXPUNGE (UIDPLUS, RFC 4315), qui n'efface que ces UID.
// Sans MOVE ni UIDPLUS, rien n'est fait : un EXPUNGE simple effacerait aussi
// les messages marques \Deleted par un autre client.
func (c *Client) Deplacer(ensemble, vers string) error {
	dest := citer(c.nomVersServeur(vers))
	if c.Capacite("MOVE") {
		_, err := c.commande("UID MOVE "+ensemble+" "+dest, nil)
		return err
	}
	if !c.Capacite("UIDPLUS") {
		return errors.New("le serveur n'annonce ni MOVE ni UIDPLUS")
	}
	if _, err := c.commande("UID COPY "+ensemble+" "+dest, nil); err != nil {
		return err
	}
	if _, err := c.commande("UID STORE "+ensemble+" +FLAGS.SILENT (\\Deleted)", nil); err != nil {
		return err
	}
	_, err := c.commande("UID EXPUNGE "+ensemble, nil)
	return err
}
