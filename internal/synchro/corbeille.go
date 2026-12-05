package synchro

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"

	"github.com/louis49/purgatorius/internal/cache"
	"github.com/louis49/purgatorius/internal/imap"
)

// Mise a la corbeille du Purgatoire : la seule action qui modifie la boite.
//
// Ce qui part est exactement ce que la revue affiche (cache.CiblesCorbeille).
// Les messages sont deplaces dossier par dossier vers la corbeille du
// serveur, par lots (UID MOVE, ou COPY + EXPUNGE cible avec UIDPLUS). Avant
// de toucher un dossier, son UIDVALIDITY est comparee a celle de la derniere
// synchro : differente, le dossier est saute (une synchro doit d'abord le
// relire). Chaque UID est ensuite verifie par sa taille : un UID absent ou
// de taille differente n'est pas deplace. Chaque lot deplace sort aussitot du
// cache et du Purgatoire, si bien qu'une interruption laisse un etat
// coherent et qu'une relance reprend ce qui reste. Combien de temps la
// corbeille garde les messages depend du serveur (sur Mailu/Dovecot, d'une
// eventuelle regle d'expunge automatique).

var (
	// ErrCorbeilleAbsente : pas de dossier corbeille sur le serveur.
	ErrCorbeilleAbsente = errors.New(`dossier "Corbeille" introuvable en IMAP`)
	// ErrEcartCorbeille : le Purgatoire ne correspond plus a ce qui etait
	// affiche ; rien n'est envoye.
	ErrEcartCorbeille = errors.New("le Purgatoire a change depuis son affichage")
	// ErrNumerotation : UIDVALIDITY d'un dossier differente de celle du cache
	// (ou dossier jamais synchronise) : une synchro doit d'abord le remettre
	// a jour. Renvoyee seulement si aucun message n'a pu partir.
	ErrNumerotation = errors.New("numerotation de la boite changee depuis la derniere synchro")
)

// lotCorbeille : messages par commande (FETCH de verification, MOVE).
// Variable pour les tests.
var lotCorbeille = 500

// BilanCorbeille : issue d'une mise a la corbeille.
type BilanCorbeille struct {
	Deplaces int   // messages mis a la corbeille
	Taille   int64 // leur taille
	Absents  int   // deja plus a leur place : retires du Purgatoire
	Ecartes  int   // laisses au Purgatoire (dossier renumerote, taille differente)
}

// MettreALaCorbeille met a la corbeille du serveur les messages du
// Purgatoire. attendu : nombre affiche par la revue (0 : pas de controle).
// rappel (peut etre nil) recoit l'avancement (deplaces, total).
func MettreALaCorbeille(ctx context.Context, c *cache.Cache, opt Options, attendu int, rappel func(faits, total int)) (BilanCorbeille, error) {
	var b BilanCorbeille
	echec := func(err error) (BilanCorbeille, error) {
		if ctx.Err() != nil {
			return b, ctx.Err()
		}
		return b, err
	}
	cibles, err := c.CiblesCorbeille()
	if err != nil {
		return b, err
	}
	if attendu > 0 && len(cibles) != attendu {
		return b, ErrEcartCorbeille
	}
	if len(cibles) == 0 {
		return b, nil
	}

	cli, err := opt.connecter(ctx)
	if err != nil {
		return echec(err)
	}
	defer cli.Fermer()
	if !cli.Capacite("MOVE") && !cli.Capacite("UIDPLUS") {
		return b, errors.New("le serveur n'annonce ni MOVE ni UIDPLUS")
	}
	dossiers, err := cli.Dossiers()
	if err != nil {
		return echec(err)
	}
	corbeille := Corbeille(dossiers)
	if corbeille == "" {
		return b, ErrCorbeilleAbsente
	}

	// Regroupement par dossier (les cibles arrivent triees par dossier).
	var groupes [][]cache.Cible
	for i, x := range cibles {
		if i == 0 || x.Dossier != cibles[i-1].Dossier {
			groupes = append(groupes, nil)
		}
		groupes[len(groupes)-1] = append(groupes[len(groupes)-1], x)
	}

	total := len(cibles)
	if rappel != nil {
		rappel(0, total)
	}
	renumerotes := 0
	for _, g := range groupes {
		if err := ctx.Err(); err != nil {
			return b, err
		}
		dossier := g[0].Dossier
		if dossier == corbeille {
			// Ne devrait pas arriver (la corbeille n'est pas synchronisee).
			b.Ecartes += len(g)
			continue
		}
		validiteCache, err := c.Meta(cleValidite(dossier))
		if err != nil {
			return b, err
		}
		etat, err := cli.Selectionner(dossier)
		if err != nil {
			var es *imap.ErreurServeur
			if errors.As(err, &es) && es.Statut == "NO" {
				// Dossier disparu ou renomme : ses messages ne sont plus a
				// leur place ; la prochaine synchro les retirera du cache.
				log.Printf("corbeille : dossier %q inaccessible : %v", dossier, err)
				b.Ecartes += len(g)
				continue
			}
			return echec(err)
		}
		if validiteCache == "" || validiteCache != strconv.FormatUint(uint64(etat.UIDValidity), 10) {
			renumerotes += len(g)
			b.Ecartes += len(g)
			continue
		}

		for i := 0; i < len(g); i += lotCorbeille {
			if err := ctx.Err(); err != nil {
				return b, err
			}
			part := g[i:min(i+lotCorbeille, len(g))]
			uids := make([]uint32, len(part))
			for k, x := range part {
				uids[k] = x.UID
			}
			tailles, err := cli.Tailles(imap.Ensemble(uids))
			if err != nil {
				return echec(err)
			}
			var surs []uint32
			var identsSurs, absents []uint64
			var taille int64
			for _, x := range part {
				t, ok := tailles[x.UID]
				switch {
				case !ok:
					absents = append(absents, x.Ident)
				case t != x.Taille:
					// Meme UID, autre message : ne devrait pas arriver sans
					// changement d'UIDVALIDITY. Prudence : on n'y touche pas.
					b.Ecartes++
				default:
					surs = append(surs, x.UID)
					identsSurs = append(identsSurs, x.Ident)
					taille += x.Taille
				}
			}
			if len(absents) > 0 {
				if err := c.SortirDeLaBoite(absents); err != nil {
					return b, err
				}
				b.Absents += len(absents)
			}
			if len(surs) == 0 {
				continue
			}
			if err := cli.Deplacer(imap.Ensemble(surs), corbeille); err != nil {
				return echec(fmt.Errorf("mise a la corbeille (%s) : %w", dossier, err))
			}
			if err := c.SortirDeLaBoite(identsSurs); err != nil {
				// Deplaces sur le serveur mais encore en cache : la prochaine
				// synchro les retirera (ils ne sont plus dans le dossier).
				return b, err
			}
			b.Deplaces += len(surs)
			b.Taille += taille
			if rappel != nil {
				rappel(b.Deplaces, total)
			}
		}
	}
	if b.Ecartes > 0 {
		log.Printf("corbeille : %d messages laisses au Purgatoire", b.Ecartes)
	}
	_ = cli.Deconnecter()
	if b.Deplaces == 0 && b.Absents == 0 && renumerotes > 0 {
		return b, ErrNumerotation
	}
	return b, nil
}
