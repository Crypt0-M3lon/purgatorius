// Package synchro remplit le cache d'un compte depuis un serveur IMAP, en
// lecture seule, et met a la corbeille le Purgatoire (corbeille.go, seule
// action qui modifie la boite).
//
// Tous les dossiers ouvrables sont lus, sauf la corbeille : un message y est
// deja en partance, et l'y « remettre » n'aurait pas de sens. Un message est
// designe par sa place (dossier, UID), valable tant que l'UIDVALIDITY du
// dossier ne change pas ; un dossier dont l'UIDVALIDITY change est relu de
// zero, sans toucher aux autres.
//
// Une synchro interrompue reprend la ou elle s'est arretee : seuls les UID
// absents du cache sont lus, du plus recent au plus ancien dans chaque
// dossier. Les messages deja en cache ne sont pas relus : leurs drapeaux (lu,
// brouillon) sont rattrapes par CONDSTORE quand le serveur l'annonce.
package synchro

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"time"

	"github.com/louis49/purgatorius/internal/cache"
	"github.com/louis49/purgatorius/internal/imap"
)

// Etapes de la synchro, dans l'ordre.
const (
	EtapeConnexion = "connexion"
	EtapeListe     = "liste"
	EtapeEntetes   = "entetes"
	EtapeTerminee  = "terminee"
)

// ErrAucunDossier : le serveur ne liste aucun dossier lisible.
var ErrAucunDossier = errors.New("aucun dossier lisible sur le serveur")

// Options d'une synchro (et de la mise a la corbeille, du test).
type Options struct {
	Identifiant string // nom d'utilisateur IMAP (souvent l'adresse)
	MotDePasse  string
	Hote        string
	Port        int // 993 par defaut (TLS implicite)
	Lot         int // messages par FETCH (1000 par defaut)
	// Connecter remplace la connexion TLS a Hote (tests : faux serveur).
	Connecter func(ctx context.Context) (*imap.Client, error)
	// AvantVidage est appele juste avant de vider un dossier du cache
	// (UIDVALIDITY changee) : le compte n'est plus complet tant que la
	// relecture n'est pas terminee. Une erreur arrete la synchro sans rien
	// vider.
	AvantVidage func() error
}

// connecter ouvre et authentifie une session.
func (opt *Options) connecter(ctx context.Context) (*imap.Client, error) {
	if opt.Connecter == nil {
		if opt.Hote == "" {
			return nil, errors.New("serveur IMAP non renseigne")
		}
		opt.Connecter = func(ctx context.Context) (*imap.Client, error) { return imap.Connecter(ctx, opt.Hote, opt.Port) }
	}
	cli, err := opt.Connecter(ctx)
	if err != nil {
		return nil, err
	}
	if err := cli.Authentifier(opt.Identifiant, opt.MotDePasse); err != nil {
		cli.Fermer()
		return nil, err
	}
	return cli, nil
}

// ALire : les dossiers a synchroniser, dans l'ordre du serveur : ouvrables,
// hors corbeille et hors dossier virtuel « tous les messages » (doublons).
func ALire(dossiers []imap.Dossier) []imap.Dossier {
	var out []imap.Dossier
	for _, d := range dossiers {
		if !d.Selectionnable() {
			continue
		}
		switch d.Usage() {
		case imap.UsageCorbeille, imap.UsageTous:
			continue
		}
		out = append(out, d)
	}
	return out
}

// Corbeille : le dossier corbeille du serveur ("" si introuvable).
func Corbeille(dossiers []imap.Dossier) string {
	// Attribut \Trash d'abord : il prime sur un dossier qui en porte le nom.
	for _, d := range dossiers {
		if d.Selectionnable() && d.Special(imap.UsageCorbeille) {
			return d.Nom
		}
	}
	for _, d := range dossiers {
		if d.Selectionnable() && d.Usage() == imap.UsageCorbeille {
			return d.Nom
		}
	}
	return ""
}

// BoiteDe : boite (filtre global de la carte) des messages d'un dossier.
func BoiteDe(d imap.Dossier) string {
	switch d.Usage() {
	case imap.UsageEnvoyes:
		return "envoye"
	case imap.UsageBrouillons:
		return "brouillon"
	}
	return "recu"
}

// Cles de la table meta, par dossier.
func cleValidite(dossier string) string { return "uidvalidity:" + dossier }
func cleModSeq(dossier string) string   { return "highestmodseq:" + dossier }

// Progression : etat transmis a l'IHM apres chaque etape et chaque lot.
type Progression struct {
	Etape              string
	Dossier            string        // dossier en cours de lecture
	Faits, Total       int           // messages lus / a lire pendant cette synchro
	DejaEnCache        int           // messages deja presents avant cette synchro
	Volume             int64         // somme des tailles des messages lus (octets)
	Octets             int64         // octets recus du serveur
	Debit              float64       // messages par seconde
	Restant            time.Duration // estimation, 0 si inconnue
	AnneeLaPlusVieille int           // annee du plus ancien message lu
}

// Bilan d'une synchro terminee.
type Bilan struct {
	Lus, Supprimes, Total int
	Actualises            int // messages en cache dont les drapeaux ont change
	Dossiers              int
	Duree                 time.Duration
	Octets                int64
}

// DuLot ne garde que les messages demandes dans le lot, une fois chacun : le
// client ecarte deja les reponses incompletes, ceci protege le cache d'une
// reponse complete mais hors lot (filet de securite, voir imap.Recuperer).
func DuLot(lot []uint32, msgs []imap.Message) []imap.Message {
	attendus := make(map[uint32]bool, len(lot))
	for _, u := range lot {
		attendus[u] = true
	}
	out := msgs[:0]
	for _, m := range msgs {
		if attendus[m.UID] {
			attendus[m.UID] = false
			out = append(out, m)
		}
	}
	return out
}

// rattraper met a jour les drapeaux des messages en cache d'un dossier
// modifies depuis la synchro precedente (compteur CONDSTORE enregistre a sa
// fin). Sans compteur (premiere synchro du dossier) ou sans CONDSTORE, rien a
// faire : les messages lus ensuite le sont en entier.
func rattraper(c *cache.Cache, cli *imap.Client, pl cache.Place, etat imap.Etat) (int, error) {
	brut, err := c.Meta(cleModSeq(pl.Dossier))
	if err != nil || brut == "" || etat.HighestModSeq == 0 {
		return 0, err
	}
	depuis, err := strconv.ParseUint(brut, 10, 64)
	if err != nil || depuis >= etat.HighestModSeq {
		return 0, nil
	}
	var changes []imap.Message
	if err := cli.Changements(depuis, func(m imap.Message) { changes = append(changes, m) }); err != nil {
		return 0, fmt.Errorf("%s : changements depuis la derniere synchro : %w", pl.Dossier, err)
	}
	return c.ActualiserDrapeaux(pl, changes)
}

// Planifier compare les UID du serveur a ceux du cache : messages a lire (du
// plus recent au plus ancien) et messages a retirer du cache.
func Planifier(serveur []uint32, enCache map[uint32]bool) (aLire, aSupprimer []uint32) {
	surServeur := make(map[uint32]bool, len(serveur))
	for _, u := range serveur {
		surServeur[u] = true
		if !enCache[u] {
			aLire = append(aLire, u)
		}
	}
	for u := range enCache {
		if !surServeur[u] {
			aSupprimer = append(aSupprimer, u)
		}
	}
	slices.Sort(aLire)
	slices.Reverse(aLire)
	slices.Sort(aSupprimer)
	return aLire, aSupprimer
}

// plan : ce qu'il reste a lire dans un dossier.
type plan struct {
	place   cache.Place
	etat    imap.Etat
	serveur []uint32
	aLire   []uint32
}

// Lancer synchronise le cache avec la boite. rappel peut etre nil.
func Lancer(ctx context.Context, c *cache.Cache, opt Options, rappel func(Progression)) (Bilan, error) {
	debut := time.Now()
	if opt.Lot <= 0 {
		opt.Lot = 1000
	}
	signaler := func(p Progression) {
		if rappel != nil {
			rappel(p)
		}
	}
	echec := func(err error) (Bilan, error) {
		if ctx.Err() != nil {
			return Bilan{}, ctx.Err()
		}
		return Bilan{}, err
	}

	signaler(Progression{Etape: EtapeConnexion})
	cli, err := opt.connecter(ctx)
	if err != nil {
		return echec(err)
	}
	defer cli.Fermer()
	tous, err := cli.Dossiers()
	if err != nil {
		return echec(err)
	}
	dossiers := ALire(tous)
	if len(dossiers) == 0 {
		return Bilan{}, ErrAucunDossier
	}

	// Dossiers disparus (supprimes ou renommes sur le serveur) : retires du
	// cache. Leurs entrees du Purgatoire tombent au nettoyage final.
	presents := map[string]bool{}
	for _, d := range dossiers {
		presents[d.Nom] = true
	}
	enCache, err := c.Dossiers()
	if err != nil {
		return echec(err)
	}
	supprimes := 0
	for _, nom := range enCache {
		if presents[nom] {
			continue
		}
		uids, err := c.UIDs(nom)
		if err != nil {
			return echec(err)
		}
		supprimes += len(uids)
		if err := c.ViderDossier(nom); err != nil {
			return echec(err)
		}
		for _, cle := range []string{cleValidite(nom), cleModSeq(nom)} {
			if err := c.EcrireMeta(cle, ""); err != nil {
				return echec(err)
			}
		}
	}

	// Premier passage : etat de chaque dossier, UID a lire et a retirer,
	// rattrapage des drapeaux.
	signaler(Progression{Etape: EtapeListe})
	var plans []plan
	actualises, dejaEnCache, totalServeur := 0, 0, 0
	avertiVidage := false
	for _, d := range dossiers {
		if err := ctx.Err(); err != nil {
			return echec(err)
		}
		pl := cache.Place{Dossier: d.Nom, Boite: BoiteDe(d)}
		etat, err := cli.Examiner(d.Nom)
		if err != nil {
			// Un dossier illisible (droits, dossier partage) ne bloque pas
			// les autres ; ce qu'on en avait reste en cache.
			var es *imap.ErreurServeur
			if errors.As(err, &es) {
				log.Printf("synchro : dossier %q ignore : %v", d.Nom, err)
				presents[d.Nom] = false
				continue
			}
			return echec(err)
		}
		pl.Validite = etat.UIDValidity

		// UIDVALIDITY changee : les UID du cache ne designent plus les memes
		// messages de ce dossier, on le relit de zero.
		validite := strconv.FormatUint(uint64(etat.UIDValidity), 10)
		vide := false
		if ancienne, err := c.Meta(cleValidite(d.Nom)); err != nil {
			return echec(err)
		} else if ancienne != "" && ancienne != validite {
			if opt.AvantVidage != nil && !avertiVidage {
				if err := opt.AvantVidage(); err != nil {
					return echec(err)
				}
				avertiVidage = true
			}
			if err := c.ViderDossier(d.Nom); err != nil {
				return echec(err)
			}
			if err := c.EcrireMeta(cleModSeq(d.Nom), ""); err != nil {
				return echec(err)
			}
			vide = true
		}
		if err := c.EcrireMeta(cleValidite(d.Nom), validite); err != nil {
			return echec(err)
		}
		// Sans compteur (premiere synchro du dossier) : on note celui du
		// debut de cette synchro, toujours anterieur a la lecture de chaque
		// message du cache.
		if anc, err := c.Meta(cleModSeq(d.Nom)); err != nil {
			return echec(err)
		} else if anc == "" && etat.HighestModSeq > 0 {
			if err := c.EcrireMeta(cleModSeq(d.Nom), strconv.FormatUint(etat.HighestModSeq, 10)); err != nil {
				return echec(err)
			}
		}

		var serveur []uint32
		if etat.Existe > 0 {
			if serveur, err = cli.RechercherUID("ALL"); err != nil {
				return echec(err)
			}
		}
		connus, err := c.UIDs(d.Nom)
		if err != nil {
			return echec(err)
		}
		aLire, aSupprimer := Planifier(serveur, connus)
		if err := c.Supprimer(d.Nom, aSupprimer); err != nil {
			return echec(err)
		}
		supprimes += len(aSupprimer)
		if !vide {
			n, err := rattraper(c, cli, pl, etat)
			if err != nil {
				return echec(err)
			}
			actualises += n
		}
		dejaEnCache += len(connus) - len(aSupprimer)
		totalServeur += len(serveur)
		plans = append(plans, plan{place: pl, etat: etat, serveur: serveur, aLire: aLire})
	}

	total := 0
	for _, x := range plans {
		total += len(x.aLire)
	}
	p := Progression{Etape: EtapeEntetes, Total: total, DejaEnCache: dejaEnCache}
	signaler(p)
	debutLecture := time.Now()
	octets0 := cli.Octets()
	for _, x := range plans {
		if len(x.aLire) == 0 {
			continue
		}
		etat, err := cli.Examiner(x.place.Dossier)
		if err != nil {
			return echec(err)
		}
		if etat.UIDValidity != x.place.Validite {
			// Renumerote entre les deux passages : la prochaine synchro le
			// relira.
			log.Printf("synchro : UIDVALIDITY de %q changee pendant la synchro", x.place.Dossier)
			continue
		}
		p.Dossier = x.place.Dossier
		for i := 0; i < len(x.aLire); i += opt.Lot {
			lot := slices.Clone(x.aLire[i:min(i+opt.Lot, len(x.aLire))])
			slices.Sort(lot)
			msgs := make([]imap.Message, 0, len(lot))
			if err := cli.Recuperer(imap.Ensemble(lot), func(m imap.Message) { msgs = append(msgs, m) }); err != nil {
				return echec(err)
			}
			msgs = DuLot(lot, msgs)
			if err := c.Enregistrer(x.place, msgs); err != nil {
				return echec(err)
			}
			for _, m := range msgs {
				p.Volume += m.Taille
				if a := m.Date.Year(); m.Date.Unix() > 0 && (p.AnneeLaPlusVieille == 0 || a < p.AnneeLaPlusVieille) {
					p.AnneeLaPlusVieille = a
				}
			}
			p.Faits += len(lot)
			p.Octets = cli.Octets() - octets0
			if ecoule := time.Since(debutLecture).Seconds(); ecoule > 0 {
				p.Debit = float64(p.Faits) / ecoule
				p.Restant = time.Duration(float64(p.Total-p.Faits) / p.Debit * float64(time.Second))
			}
			signaler(p)
		}
	}

	// Les messages du Purgatoire disparus du serveur peuvent en sortir, mais
	// seulement si le cache reflete toute la boite : un lot incomplet, ou un
	// dossier ignore, laisse des absents dont les entrees seraient perdues
	// alors qu'ils sont toujours sur le serveur.
	complet := true
	for _, d := range dossiers {
		if !presents[d.Nom] {
			complet = false
		}
	}
	for _, x := range plans {
		connus, err := c.UIDs(x.place.Dossier)
		if err != nil {
			return echec(err)
		}
		for _, u := range x.serveur {
			if !connus[u] {
				complet = false
				break
			}
		}
	}
	if !complet {
		log.Printf("synchro : cache incomplet, Purgatoire non nettoye")
	} else if _, err := c.NettoyerPurgatoire(); err != nil {
		return echec(err)
	}
	for _, x := range plans {
		if x.etat.HighestModSeq > 0 {
			if err := c.EcrireMeta(cleModSeq(x.place.Dossier), strconv.FormatUint(x.etat.HighestModSeq, 10)); err != nil {
				return echec(err)
			}
		}
	}
	if err := c.EcrireMeta("derniere_synchro", time.Now().UTC().Format(time.RFC3339)); err != nil {
		return echec(err)
	}
	_ = cli.Deconnecter()

	b := Bilan{Lus: p.Faits, Supprimes: supprimes, Total: totalServeur, Actualises: actualises, Dossiers: len(plans), Duree: time.Since(debut), Octets: cli.Octets()}
	signaler(Progression{Etape: EtapeTerminee, Faits: p.Faits, Total: p.Total, Volume: p.Volume, Octets: p.Octets, Debit: p.Debit})
	return b, nil
}
