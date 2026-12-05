package synchro

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"

	"github.com/louis49/purgatorius/internal/imap"
)

// Tester verifie le serveur et les identifiants et renvoie le nombre de
// messages des dossiers qui seront lus (STATUS, sans rien ouvrir ni
// modifier).
func Tester(ctx context.Context, opt Options) (int, error) {
	cli, err := opt.connecter(ctx)
	if err != nil {
		return 0, err
	}
	defer cli.Fermer()
	dossiers, err := cli.Dossiers()
	if err != nil {
		return 0, err
	}
	lus := ALire(dossiers)
	if len(lus) == 0 {
		return 0, ErrAucunDossier
	}
	total := 0
	for _, d := range lus {
		n, err := cli.NombreMessages(d.Nom)
		if err != nil {
			var es *imap.ErreurServeur
			if errors.As(err, &es) {
				continue
			}
			return 0, err
		}
		if n > 0 {
			total += n
		}
	}
	_ = cli.Deconnecter()
	return total, nil
}

// Codes d'erreur transmis a l'IHM (traduits cote front).
const (
	ErreurAuthentification = "authentification"
	ErreurAucunDossier     = "aucun_dossier"
	ErreurCertificat       = "certificat"
	ErreurReseau           = "reseau"
	ErreurAnnulee          = "annulee"
	ErreurAutre            = "autre"
)

// CodeErreur classe une erreur de connexion ou de synchro pour l'IHM.
func CodeErreur(err error) string {
	var ne net.Error
	var oe *net.OpError
	var ce *tls.CertificateVerificationError
	var ue x509.UnknownAuthorityError
	var he x509.HostnameError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return ErreurAnnulee
	case errors.Is(err, imap.ErrAuthentification):
		return ErreurAuthentification
	case errors.Is(err, ErrAucunDossier):
		return ErreurAucunDossier
	case errors.As(err, &ce), errors.As(err, &ue), errors.As(err, &he):
		return ErreurCertificat
	case errors.As(err, &oe), errors.As(err, &ne), errors.Is(err, context.DeadlineExceeded):
		return ErreurReseau
	}
	return ErreurAutre
}
