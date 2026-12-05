// Package imaptest est un faux serveur IMAP pour les tests : des dossiers en
// memoire (INBOX, dossiers supplementaires, corbeille), qui repondent aux
// commandes du client imap sur une connexion net.Pipe et enregistrent chaque
// commande recue. Importe seulement par des tests : il n'entre pas dans
// l'application.
package imaptest

import (
	"bufio"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/louis49/purgatorius/internal/imap"
)

// Message : un message d'un dossier.
type Message struct {
	UID       uint32
	Taille    int64
	Date      time.Time
	Lu        bool
	Brouillon bool   // drapeau \Draft
	De        string // ex. "Nom <a@x.example>"
	Objet     string
	ModSeq    uint64 // derniere modification (CONDSTORE)
	supprime  bool   // drapeau \Deleted (repli sans MOVE)
}

// Dossier : un dossier supplementaire (en plus d'INBOX et de la corbeille).
type Dossier struct {
	Nom         string
	Attributs   []string // ex. `\Sent` ; ignores si la boite est SansSpecialUse
	UIDValidity uint32
	Messages    []Message
}

// Boite : etat du faux serveur et reglages.
type Boite struct {
	mu sync.Mutex
	// UIDValidity et Messages : ceux d'INBOX.
	UIDValidity uint32
	Messages    []Message
	// Dossiers : dossiers supplementaires, listes dans cet ordre apres INBOX.
	Dossiers []*Dossier
	// Corbeille : messages deplaces vers la corbeille (dossier NomCorbeille).
	Corbeille []Message
	// SansSpecialUse : ni capacite SPECIAL-USE ni attributs \Sent, \Trash...
	SansSpecialUse bool
	// SansMove : pas de capacite MOVE (repli COPY + STORE + UID EXPUNGE).
	SansMove bool
	// CoupureApres : coupe la connexion au debut du n-ieme UID FETCH complet
	// (1 = le premier) ; 0 : jamais. Simule une synchro interrompue.
	CoupureApres int
	// Intrus : reponse non sollicitee glissee apres le premier message de
	// chaque UID FETCH complet (ex. "* 9 FETCH (UID 8 FLAGS (\\Seen))").
	Intrus string
	// MotDePasse : si non vide, LOGIN n'accepte que lui (sinon tout).
	MotDePasse string
	// Lenteur : attente avant de repondre a chaque UID FETCH complet.
	Lenteur time.Duration
	// Omis : UID annonces par SEARCH mais absents des reponses aux UID FETCH
	// complets (lot incomplet, accepte avec OK), dans tout dossier.
	Omis map[uint32]bool
	// CoupureMoveApres : coupe la connexion au n-ieme UID MOVE (1 = le
	// premier), sans rien deplacer ; 0 : jamais.
	CoupureMoveApres int
	moves            int

	selection string
	fetchs    int
	commandes []string
}

// NomCorbeille : nom du dossier corbeille annonce par LIST.
const NomCorbeille = "Trash"

// Commandes : commandes recues (sans etiquette), dans l'ordre.
func (b *Boite) Commandes() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.commandes...)
}

// OublierCommandes efface les commandes recues.
func (b *Boite) OublierCommandes() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.commandes = nil
}

// dossier renvoie les messages et l'UIDVALIDITY d'un dossier (nil si
// inconnu).
func (b *Boite) dossier(nom string) (*[]Message, *uint32) {
	switch nom {
	case "INBOX":
		return &b.Messages, &b.UIDValidity
	case NomCorbeille:
		var v uint32 = 7
		return &b.Corbeille, &v
	}
	for _, d := range b.Dossiers {
		if d.Nom == nom {
			return &d.Messages, &d.UIDValidity
		}
	}
	return nil, nil
}

// DansDossier renvoie une copie des messages d'un dossier.
func (b *Boite) DansDossier(nom string) []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	msgs, _ := b.dossier(nom)
	if msgs == nil {
		return nil
	}
	return append([]Message(nil), (*msgs)...)
}

func plusGrandModSeq(msgs []Message) uint64 {
	var m uint64 = 1
	for _, x := range msgs {
		if x.ModSeq > m {
			m = x.ModSeq
		}
	}
	return m
}

// HighestModSeq : plus grand ModSeq d'INBOX.
func (b *Boite) HighestModSeq() uint64 { return plusGrandModSeq(b.Messages) }

// Modifier change un message d'INBOX (drapeaux) et avance son ModSeq.
func (b *Boite) Modifier(uid uint32, f func(*Message)) { b.ModifierDans("INBOX", uid, f) }

// ModifierDans change un message d'un dossier et avance son ModSeq, comme
// une action de l'utilisateur dans un autre client.
func (b *Boite) ModifierDans(dossier string, uid uint32, f func(*Message)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	msgs, _ := b.dossier(dossier)
	h := plusGrandModSeq(*msgs)
	for i := range *msgs {
		if (*msgs)[i].UID == uid {
			f(&(*msgs)[i])
			(*msgs)[i].ModSeq = h + 1
		}
	}
}

// Connecter ouvre une session sur la fausse boite (accueil lu).
func (b *Boite) Connecter(t testing.TB) *imap.Client {
	t.Helper()
	cli, srv := net.Pipe()
	go b.servir(srv)
	c, err := imap.SurConnexion(cli)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Fermer() })
	return c
}

// verbesAutorises : tout ce qu'une session en lecture seule peut envoyer.
var verbesAutorises = map[string]bool{
	"LOGIN": true, "CAPABILITY": true, "ENABLE": true, "LIST": true, "EXAMINE": true,
	"STATUS": true, "UID SEARCH": true, "UID FETCH": true, "NOOP": true, "LOGOUT": true,
}

// VerifierLectureSeule echoue si une commande recue peut modifier la boite :
// verbe hors liste (SELECT, STORE, EXPUNGE, COPY, MOVE...), ou FETCH d'un
// contenu qui pose le drapeau \Seen : BODY[...] ou BINARY[...] sans PEEK,
// RFC822 et RFC822.TEXT (RFC822.SIZE et RFC822.HEADER ne le posent pas).
func (b *Boite) VerifierLectureSeule(t testing.TB) {
	t.Helper()
	for _, cmd := range b.Commandes() {
		if !verbesAutorises[verbe(cmd)] {
			t.Errorf("commande hors lecture seule : %q", cmd)
		}
		if reMarqueLu.MatchString(cmd) {
			t.Errorf("contenu lu sans PEEK (marque le message lu) : %q", cmd)
		}
	}
}

// reMarqueLu : elements de FETCH qui marquent le message lu.
var reMarqueLu = regexp.MustCompile(`(?i)\b(BODY\[|BINARY\[|RFC822(\.TEXT)?([\s)]|$))`)

func verbe(cmd string) string {
	v, reste, _ := strings.Cut(cmd, " ")
	v = strings.ToUpper(v)
	if v == "UID" {
		v2, _, _ := strings.Cut(reste, " ")
		v += " " + strings.ToUpper(v2)
	}
	return v
}

var (
	reTailles      = regexp.MustCompile(`^UID FETCH (\S+) \(UID RFC822\.SIZE\)$`)
	reFetchComplet = regexp.MustCompile(`^UID FETCH (\S+) \(UID RFC822\.SIZE `)
	reChangements  = regexp.MustCompile(`^UID FETCH 1:\* \(UID FLAGS\) \(CHANGEDSINCE (\d+)\)$`)
	reLogin        = regexp.MustCompile(`^LOGIN "[^"]*" "(.*)"$`)
	reOuvrir       = regexp.MustCompile(`^(?:SELECT|EXAMINE) "(.*?)"`)
	reStatus       = regexp.MustCompile(`^STATUS "(.*)" \(MESSAGES\)$`)
	reDeplacer     = regexp.MustCompile(`^UID MOVE (\S+) "(.*)"$`)
	reCopier       = regexp.MustCompile(`^UID COPY (\S+) "(.*)"$`)
	reSupprimer    = regexp.MustCompile(`^UID STORE (\S+) \+FLAGS\.SILENT \(\\Deleted\)$`)
	reExpunge      = regexp.MustCompile(`^UID EXPUNGE (\S+)$`)
)

func (b *Boite) servir(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	ecrire := func(s string) { w.WriteString(s); w.Flush() }
	ecrire("* OK Dovecot ready.\r\n")
	for {
		ligne, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, cmd, _ := strings.Cut(strings.TrimRight(ligne, "\r\n"), " ")
		b.mu.Lock()
		b.commandes = append(b.commandes, cmd)
		rep, couper := b.repondre(tag, cmd)
		b.mu.Unlock()
		if couper {
			return
		}
		if b.Lenteur > 0 && reFetchComplet.MatchString(cmd) {
			time.Sleep(b.Lenteur)
		}
		ecrire(rep)
		if verbe(cmd) == "LOGOUT" {
			return
		}
	}
}

func (b *Boite) ligneList(nom string, attributs ...string) string {
	if b.SansSpecialUse {
		attributs = nil
	}
	return "* LIST (" + strings.Join(append([]string{`\HasNoChildren`}, attributs...), " ") + ") \"/\" \"" + nom + "\"\r\n"
}

// repondre construit la reponse a une commande (sous verrou).
func (b *Boite) repondre(tag, cmd string) (string, bool) {
	ok := tag + " OK Success\r\n"
	msgs, _ := b.dossier(b.selection)
	switch v := verbe(cmd); {
	case v == "LOGIN":
		if m := reLogin.FindStringSubmatch(cmd); b.MotDePasse != "" && (m == nil || m[1] != b.MotDePasse) {
			return tag + " NO [AUTHENTICATIONFAILED] Authentication failed.\r\n", false
		}
		return ok, false
	case v == "CAPABILITY":
		caps := "IMAP4rev1 CONDSTORE ENABLE UTF8=ACCEPT UIDPLUS"
		if !b.SansSpecialUse {
			caps += " SPECIAL-USE"
		}
		if !b.SansMove {
			caps += " MOVE"
		}
		return "* CAPABILITY " + caps + "\r\n" + ok, false
	case v == "ENABLE":
		return "* ENABLED UTF8=ACCEPT\r\n" + ok, false
	case v == "LIST":
		s := b.ligneList("INBOX")
		for _, d := range b.Dossiers {
			s += b.ligneList(d.Nom, d.Attributs...)
		}
		s += b.ligneList(NomCorbeille, `\Trash`)
		return s + ok, false
	case v == "SELECT" || v == "EXAMINE":
		nom := reOuvrir.FindStringSubmatch(cmd)
		if nom == nil {
			return tag + " BAD syntaxe\r\n", false
		}
		m, val := b.dossier(nom[1])
		if m == nil {
			return tag + " NO Mailbox doesn't exist: " + nom[1] + "\r\n", false
		}
		b.selection = nom[1]
		mode := "READ-WRITE"
		if v == "EXAMINE" {
			mode = "READ-ONLY"
		}
		return fmt.Sprintf("* %d EXISTS\r\n* OK [UIDVALIDITY %d] UIDs valid.\r\n* OK [HIGHESTMODSEQ %d] Highest\r\n%s OK [%s] Success\r\n",
			len(*m), *val, plusGrandModSeq(*m), tag, mode), false
	case v == "STATUS":
		nom := reStatus.FindStringSubmatch(cmd)
		if nom == nil {
			return tag + " BAD syntaxe\r\n", false
		}
		m, _ := b.dossier(nom[1])
		if m == nil {
			return tag + " NO Mailbox doesn't exist\r\n", false
		}
		return fmt.Sprintf("* STATUS \"%s\" (MESSAGES %d)\r\n%s", nom[1], len(*m), ok), false
	case msgs == nil:
		if v == "LOGOUT" {
			return "* BYE Logging out\r\n" + ok, false
		}
		return tag + " BAD No mailbox selected\r\n", false
	case reTailles.MatchString(cmd):
		voulus := ensemble(reTailles.FindStringSubmatch(cmd)[1])
		var s strings.Builder
		for i, m := range *msgs {
			if voulus(m.UID) {
				fmt.Fprintf(&s, "* %d FETCH (UID %d RFC822.SIZE %d)\r\n", i+1, m.UID, m.Taille)
			}
		}
		return s.String() + ok, false
	case reDeplacer.MatchString(cmd):
		if b.SansMove {
			return tag + " BAD commande inconnue\r\n", false
		}
		m := reDeplacer.FindStringSubmatch(cmd)
		b.moves++
		if b.CoupureMoveApres > 0 && b.moves >= b.CoupureMoveApres {
			return "", true
		}
		if m[2] != NomCorbeille {
			return tag + " NO [TRYCREATE] dossier inconnu\r\n", false
		}
		return b.retirer(msgs, ensemble(m[1]), true) + ok, false
	case reCopier.MatchString(cmd):
		m := reCopier.FindStringSubmatch(cmd)
		if m[2] != NomCorbeille {
			return tag + " NO [TRYCREATE] dossier inconnu\r\n", false
		}
		voulus := ensemble(m[1])
		for _, x := range *msgs {
			if voulus(x.UID) {
				b.Corbeille = append(b.Corbeille, x)
			}
		}
		return ok, false
	case reSupprimer.MatchString(cmd):
		voulus := ensemble(reSupprimer.FindStringSubmatch(cmd)[1])
		for i := range *msgs {
			if voulus((*msgs)[i].UID) {
				(*msgs)[i].supprime = true
			}
		}
		return ok, false
	case reExpunge.MatchString(cmd):
		voulus := ensemble(reExpunge.FindStringSubmatch(cmd)[1])
		return b.retirer(msgs, func(u uint32) bool {
			for _, x := range *msgs {
				if x.UID == u {
					return voulus(u) && x.supprime
				}
			}
			return false
		}, false) + ok, false
	case cmd == "UID SEARCH ALL":
		var uids []string
		for _, m := range *msgs {
			uids = append(uids, strconv.FormatUint(uint64(m.UID), 10))
		}
		return "* SEARCH " + strings.Join(uids, " ") + "\r\n" + ok, false
	case reChangements.MatchString(cmd):
		depuis, _ := strconv.ParseUint(reChangements.FindStringSubmatch(cmd)[1], 10, 64)
		var s strings.Builder
		for i, m := range *msgs {
			if m.ModSeq > depuis {
				fmt.Fprintf(&s, "* %d FETCH (UID %d FLAGS (%s) MODSEQ (%d))\r\n", i+1, m.UID, drapeaux(m), m.ModSeq)
			}
		}
		return s.String() + ok, false
	case reFetchComplet.MatchString(cmd):
		b.fetchs++
		if b.CoupureApres > 0 && b.fetchs >= b.CoupureApres {
			return "", true
		}
		voulus := ensemble(reFetchComplet.FindStringSubmatch(cmd)[1])
		var s strings.Builder
		premier := true
		for i, m := range *msgs {
			if !voulus(m.UID) || b.Omis[m.UID] {
				continue
			}
			s.WriteString(fetchComplet(i+1, m))
			if premier && b.Intrus != "" {
				s.WriteString(b.Intrus + "\r\n")
			}
			premier = false
		}
		return s.String() + ok, false
	case v == "LOGOUT":
		return "* BYE Logging out\r\n" + ok, false
	}
	return tag + " BAD commande inconnue du faux serveur\r\n", false
}

// retirer enleve du dossier les messages voulus (EXPUNGE), en les copiant a
// la corbeille si versCorbeille.
func (b *Boite) retirer(msgs *[]Message, voulus func(uint32) bool, versCorbeille bool) string {
	var s strings.Builder
	var reste []Message
	retires := 0
	for i, x := range *msgs {
		if voulus(x.UID) {
			if versCorbeille {
				b.Corbeille = append(b.Corbeille, x)
			}
			fmt.Fprintf(&s, "* %d EXPUNGE\r\n", i+1-retires) // numeros decales par les precedents
			retires++
			continue
		}
		reste = append(reste, x)
	}
	*msgs = reste
	return s.String()
}

func drapeaux(m Message) string {
	var d []string
	if m.Lu {
		d = append(d, `\Seen`)
	}
	if m.Brouillon {
		d = append(d, `\Draft`)
	}
	return strings.Join(d, " ")
}

func fetchComplet(seq int, m Message) string {
	entetes := "From: " + m.De + "\r\nSubject: " + m.Objet + "\r\n\r\n"
	return fmt.Sprintf("* %d FETCH (UID %d RFC822.SIZE %d INTERNALDATE \"%s\" FLAGS (%s) "+
		"BODYSTRUCTURE (\"text\" \"plain\" (\"charset\" \"utf-8\") NIL NIL \"7bit\" 10 1 NIL NIL NIL) "+
		"BODY[HEADER.FIELDS (FROM SUBJECT TO CC)] {%d}\r\n%s)\r\n",
		seq, m.UID, m.Taille, m.Date.Format("_2-Jan-2006 15:04:05 -0700"), drapeaux(m), len(entetes), entetes)
}

// ensemble interprete un ensemble d'UID IMAP ("1:3,7,9:10").
func ensemble(s string) func(uint32) bool {
	type plage struct{ a, b uint32 }
	var plages []plage
	for _, p := range strings.Split(s, ",") {
		a, b, ok := strings.Cut(p, ":")
		x, _ := strconv.ParseUint(a, 10, 32)
		y := x
		if ok {
			y, _ = strconv.ParseUint(b, 10, 32)
		}
		if x > y {
			x, y = y, x
		}
		plages = append(plages, plage{uint32(x), uint32(y)})
	}
	sort.Slice(plages, func(i, j int) bool { return plages[i].a < plages[j].a })
	return func(u uint32) bool {
		for _, p := range plages {
			if u >= p.a && u <= p.b {
				return true
			}
		}
		return false
	}
}
