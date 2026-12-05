package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/louis49/purgatorius/internal/comptes"
	"github.com/louis49/purgatorius/internal/secrets"
	"github.com/louis49/purgatorius/internal/store"
	"github.com/louis49/purgatorius/internal/synchro"
)

// CompteVue : un compte tel que l'IHM l'affiche (jamais de secret).
type CompteVue struct {
	ID              string `json:"id"`
	Nom             string `json:"nom"`
	Adresse         string `json:"adresse"`
	Hote            string `json:"hote"`
	Port            int    `json:"port"`
	Identifiant     string `json:"identifiant"`
	Couleur         string `json:"couleur"`
	SynchroComplete bool   `json:"synchroComplete"`
	DerniereSynchro string `json:"derniereSynchro"` // RFC 3339, vide si jamais
}

// EtatApp : ce dont l'IHM a besoin au lancement.
type EtatApp struct {
	Comptes     []CompteVue `json:"comptes"`
	Actif       string      `json:"actif"`
	Langue      string      `json:"langue"`
	Version     string      `json:"version"`
	CoffreRepli bool        `json:"coffreRepli"` // Linux sans coffre : secrets en fichier 0600
	Erreur      string      `json:"erreur"`      // registre illisible, par exemple
}

func vue(c comptes.Compte) CompteVue {
	v := CompteVue{ID: c.ID, Nom: c.Nom, Adresse: c.Adresse, Hote: c.Hote, Port: c.Port, Identifiant: c.Identifiant,
		Couleur: c.Couleur, SynchroComplete: c.SynchroComplete}
	if c.DerniereSynchro != nil {
		v.DerniereSynchro = c.DerniereSynchro.Format(time.RFC3339)
	}
	return v
}

// Etat renvoie les comptes, le compte actif et la langue.
func (a *App) Etat() EtatApp {
	e := EtatApp{Version: a.version, Comptes: []CompteVue{}, CoffreRepli: secrets.Repli()}
	r, err := comptes.Lire()
	if err != nil {
		e.Erreur = err.Error()
		return e
	}
	for _, c := range r.Comptes {
		e.Comptes = append(e.Comptes, vue(c))
	}
	e.Actif, e.Langue = r.Actif, r.Langue
	if _, ok := r.Compte(e.Actif); !ok && len(r.Comptes) > 0 {
		e.Actif = r.Comptes[0].ID
	}
	return e
}

// ResultatTest : issue d'un test de connexion.
type ResultatTest struct {
	OK       bool   `json:"ok"`
	Messages int    `json:"messages"`
	Code     string `json:"code"`   // voir synchro.CodeErreur
	Detail   string `json:"detail"` // texte du serveur, jamais le mot de passe
}

// Connexion : serveur et identifiants saisis pour un compte.
type Connexion struct {
	Adresse     string `json:"adresse"`
	Hote        string `json:"hote"`
	Port        int    `json:"port"`        // 0 : 993
	Identifiant string `json:"identifiant"` // vide : l'adresse
	MotDePasse  string `json:"motDePasse"`
}

// normaliser verifie et met en forme la saisie ; renvoie un code d'erreur
// pour l'IHM ("" si valide).
func (k *Connexion) normaliser() string {
	k.Adresse = comptes.NormaliserAdresse(k.Adresse)
	k.Hote = comptes.NormaliserHote(k.Hote)
	k.Identifiant = strings.TrimSpace(k.Identifiant)
	switch {
	case !comptes.AdresseValide(k.Adresse):
		return "adresse_invalide"
	case !comptes.HoteValide(k.Hote):
		return "hote_invalide"
	case !comptes.PortValide(k.Port):
		return "port_invalide"
	case k.MotDePasse == "" || strings.ContainsAny(k.MotDePasse+k.Identifiant, "\r\n"):
		return synchro.ErreurAuthentification
	}
	return ""
}

// options : options de synchro d'un compte.
func (a *App) options(c comptes.Compte, mdp string) synchro.Options {
	return synchro.Options{Identifiant: c.Login(), MotDePasse: mdp, Hote: c.Hote, Port: c.Port, Connecter: a.connecterIMAP}
}

// TesterConnexion verifie le serveur et les identifiants, en lecture seule,
// et compte les messages des dossiers qui seront lus.
func (a *App) TesterConnexion(k Connexion) ResultatTest {
	if code := k.normaliser(); code != "" {
		return ResultatTest{Code: code}
	}
	ctx, annuler := context.WithTimeout(a.contexte(), 45*time.Second)
	defer annuler()
	c := comptes.Compte{Adresse: k.Adresse, Hote: k.Hote, Port: k.Port, Identifiant: k.Identifiant}
	n, err := synchro.Tester(ctx, a.options(c, k.MotDePasse))
	if err != nil {
		return ResultatTest{Code: synchro.CodeErreur(err), Detail: err.Error()}
	}
	return ResultatTest{OK: true, Messages: n}
}

// ChangerMotDePasse remplace le mot de passe d'un compte. Le nouveau est
// d'abord teste aupres du serveur, en lecture seule ; il n'est enregistre que
// si le test reussit. Une synchro en cours (avec l'ancien) est arretee : la
// suivante prendra le nouveau.
func (a *App) ChangerMotDePasse(id, motDePasse string) ResultatTest {
	r, err := comptes.Lire()
	if err != nil {
		return ResultatTest{Code: synchro.ErreurAutre, Detail: err.Error()}
	}
	c, ok := r.Compte(id)
	if !ok {
		return ResultatTest{Code: synchro.ErreurAutre, Detail: "compte inconnu"}
	}
	if motDePasse == "" {
		return ResultatTest{Code: synchro.ErreurAuthentification}
	}
	res := a.TesterConnexion(Connexion{Adresse: c.Adresse, Hote: c.Hote, Port: c.Port, Identifiant: c.Identifiant, MotDePasse: motDePasse})
	if !res.OK {
		return res
	}
	if err := a.arreterSynchro(id, 10*time.Second); err != nil {
		return ResultatTest{Code: synchro.ErreurAutre, Detail: err.Error()}
	}
	if err := secrets.Ecrire(secrets.Cle{ID: id, Adresse: c.Adresse}, motDePasse); err != nil {
		return ResultatTest{Code: "coffre", Detail: err.Error()}
	}
	return res
}

// NouveauCompte : saisie du formulaire de creation de profil.
type NouveauCompte struct {
	Nom         string `json:"nom"`
	Couleur     string `json:"couleur"`
	Adresse     string `json:"adresse"`
	Hote        string `json:"hote"`
	Port        int    `json:"port"`
	Identifiant string `json:"identifiant"`
	MotDePasse  string `json:"motDePasse"`
}

// AjouterCompte range le mot de passe dans le coffre, enregistre le compte (ou
// met a jour un compte de meme adresse) et en fait le compte actif.
func (a *App) AjouterCompte(n NouveauCompte) (CompteVue, error) {
	k := Connexion{Adresse: n.Adresse, Hote: n.Hote, Port: n.Port, Identifiant: n.Identifiant, MotDePasse: n.MotDePasse}
	if code := k.normaliser(); code != "" {
		return CompteVue{}, errors.New("saisie invalide : " + code)
	}
	n.Adresse, n.Hote, n.Identifiant = k.Adresse, k.Hote, k.Identifiant
	adresse := n.Adresse
	if !comptes.CouleurValide(n.Couleur) {
		n.Couleur = "#60A5FA" // bleu de la palette « Bonbon »
	}
	nom := strings.TrimSpace(n.Nom)
	if nom == "" {
		nom = adresse
	}
	mdp := n.MotDePasse
	id := comptes.ID(adresse)
	if err := secrets.Ecrire(secrets.Cle{ID: id, Adresse: adresse}, mdp); err != nil {
		return CompteVue{}, fmt.Errorf("coffre du systeme : %w", err)
	}
	var cv CompteVue
	_, err := comptes.Modifier(func(r *comptes.Registre) error {
		if c, ok := r.Compte(id); ok {
			if c.Hote != "" && (c.Hote != n.Hote || c.Port != n.Port) {
				// Autre serveur : le cache decrit l'ancien ; il sera relu
				// (ses UIDVALIDITY ne correspondront pas, ou ses dossiers).
				c.SynchroComplete = false
			}
			c.Nom, c.Couleur = nom, n.Couleur
			c.Hote, c.Port, c.Identifiant = n.Hote, n.Port, n.Identifiant
			cv = vue(*c)
		} else {
			c := comptes.Compte{ID: id, Nom: nom, Adresse: adresse, Hote: n.Hote, Port: n.Port, Identifiant: n.Identifiant,
				Couleur: n.Couleur, Mode: comptes.ModeMotDePasse, CreeLe: time.Now().UTC()}
			r.Comptes = append(r.Comptes, c)
			cv = vue(c)
		}
		r.Actif = id
		return nil
	})
	return cv, err
}

// ModifierCompte change le nom affiche et la couleur d'un compte. Un nom vide
// redevient l'adresse ; une couleur invalide est refusee.
func (a *App) ModifierCompte(id, nom, couleur string) (CompteVue, error) {
	if !comptes.CouleurValide(couleur) {
		return CompteVue{}, errors.New("couleur invalide")
	}
	nom = strings.TrimSpace(nom)
	var cv CompteVue
	_, err := comptes.Modifier(func(r *comptes.Registre) error {
		c, ok := r.Compte(id)
		if !ok {
			return errors.New("compte inconnu")
		}
		if nom == "" {
			nom = c.Adresse
		}
		c.Nom, c.Couleur = nom, couleur
		cv = vue(*c)
		return nil
	})
	return cv, err
}

// ChoisirCompte fait de id le compte actif.
func (a *App) ChoisirCompte(id string) error {
	_, err := comptes.Modifier(func(r *comptes.Registre) error {
		if _, ok := r.Compte(id); !ok {
			return errors.New("compte inconnu")
		}
		r.Actif = id
		return nil
	})
	return err
}

// DefinirLangue memorise la langue de l'interface ("fr" ou "en").
func (a *App) DefinirLangue(langue string) error {
	if langue != "fr" && langue != "en" {
		return errors.New("langue non prise en charge")
	}
	_, err := comptes.Modifier(func(r *comptes.Registre) error { r.Langue = langue; return nil })
	return err
}

// SupprimerCompte arrete sa synchro (et attend qu'elle ait fini : elle
// pourrait recreer le cache ou, sous Windows, en bloquer l'effacement), efface
// son secret, puis son cache et ses donnees, et le retire du registre. Dans
// cet ordre : un echec ne detruit jamais le Purgatoire (travail de
// l'utilisateur, non re-derivable) avant que le secret ne soit efface, et
// chaque etape tolere ce qui est deja absent, si bien qu'un nouvel essai
// reprend la ou le precedent s'est arrete. Pendant la suppression, rien ne
// peut rouvrir le compte (verifierCompte). Rien n'est modifie sur le serveur.
func (a *App) SupprimerCompte(id string) error {
	a.mu.Lock()
	if a.suppressions[id] {
		a.mu.Unlock()
		return errSuppression
	}
	if a.corbeilles[id] {
		a.mu.Unlock()
		return errCorbeilleEnCours
	}
	a.suppressions[id] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.suppressions, id)
		a.mu.Unlock()
	}()
	if err := a.arreterSynchro(id, 10*time.Second); err != nil {
		return err
	}
	a.fermerLecteur(id)
	r, err := comptes.Lire()
	if err != nil {
		return err
	}
	c, ok := r.Compte(id)
	if !ok {
		return errors.New("compte inconnu")
	}
	if err := a.supprimerSecret(secrets.Cle{ID: id, Adresse: c.Adresse}); err != nil {
		return fmt.Errorf("coffre du systeme : %w", err)
	}
	for _, d := range []string{"cache/comptes/" + id, "travail/comptes/" + id} {
		if err := store.RemoveDir(d); err != nil {
			return err
		}
	}
	_, err = comptes.Modifier(func(r *comptes.Registre) error {
		reste := r.Comptes[:0]
		for _, x := range r.Comptes {
			if x.ID != id {
				reste = append(reste, x)
			}
		}
		r.Comptes = reste
		if r.Actif == id {
			r.Actif = ""
			if len(reste) > 0 {
				r.Actif = reste[0].ID
			}
		}
		return nil
	})
	return err
}

func (a *App) contexte() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}
