<p align="center">
  <img src="build/appicon.png" alt="Icône de Purgatorius" width="128">
</p>

# Purgatorius IMAP

> **Fork IMAP générique** de [louis49/purgatorius](https://github.com/louis49/purgatorius)
> (Gmail seul). Même interface, pour n'importe quel serveur IMAP (Dovecot,
> Mailu, Cyrus...), avec une carte **par dossier** au lieu de « Tous les
> messages ». Voir [Différences avec Purgatorius](#différences-avec-purgatorius-gmail).

[![CI](https://github.com/louis49/purgatorius/actions/workflows/ci.yml/badge.svg)](https://github.com/louis49/purgatorius/actions)
[![Release](https://img.shields.io/github/v/release/louis49/purgatorius?include_prereleases)](https://github.com/louis49/purgatorius/releases)
[![Downloads](https://img.shields.io/github/downloads/louis49/purgatorius/total)](https://github.com/louis49/purgatorius/releases)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL_v3-blue.svg)](LICENSE)

[![Donate](https://badgen.net/badge/paypal/donate?icon=https://simpleicons.now.sh/paypal/fff)](https://www.paypal.com/donate/?hosted_button_id=B8NGNPFGK69BY)
[![Donate](https://badgen.net/badge/buymeacoffee/donate?icon=https://simpleicons.now.sh/buymeacoffee/fff)](https://www.buymeacoffee.com/louis49github)

Application de bureau libre pour faire le ménage dans une boîte IMAP. Un
treemap interactif montre où passent la place et le bruit (par dossier,
domaine, expéditeur, titre, période...) : on zoome dans les blocs, puis on met
une sélection à la corbeille.

Deux usages, une seule vue, par bascule de la métrique de surface :

- **libérer du quota** : surface = taille des messages ;
- **désencombrer** : surface = nombre de messages.

## Aperçu

<p align="center">
  <img src="images/carte.webp" alt="Carte de Purgatorius : boîte de 123 456 messages répartie par domaine en treemap, détail du domaine choisi à droite, Purgatoire de 10 430 messages (1,4 Go) en haut. Données fictives" width="900">
</p>

## Principes

- Accès IMAP en TLS implicite (IMAPS, port 993 par défaut ; certificat
  vérifié contre les autorités du système), par identifiant et mot de passe
  (ou jeton d'application si le serveur en délivre). Le mot de passe est rangé
  dans le trousseau du système ; sous Linux sans trousseau, dans un fichier
  lisible par vous seul. Aucun serveur tiers, aucune donnée ne quitte
  l'ordinateur en dehors des échanges avec votre serveur.
- Cache local SQLite des seules métadonnées (dossier, expéditeur,
  destinataires, objet, date, taille, type et taille des pièces jointes),
  jamais du corps des messages. La lecture ne marque aucun message comme lu
  (EXAMINE, BODY.PEEK).
- Seule action : le déplacement vers la corbeille du serveur des messages
  réunis dans le Purgatoire. Ils y restent récupérables jusqu'à ce qu'elle
  soit vidée.

## Différences avec Purgatorius (Gmail)

- **Serveur au choix** : hôte, port et identifiant saisis à la création du
  compte (l'hôte est proposé d'après l'adresse : `mail.<domaine>`).
- **Une carte par dossier** : tous les dossiers ouvrables sont lus, sauf la
  corbeille (et un éventuel dossier virtuel `\All`). L'axe **Dossier** est en
  tête de la pile par défaut ; les dossiers d'envoi et de brouillons
  (attributs SPECIAL-USE `\Sent`, `\Drafts`, ou noms usuels à défaut)
  alimentent le filtre « Envoyés » / « Brouillons ».
- **Identité d'un message** : sa place (dossier, UIDVALIDITY, UID), et non
  `X-GM-MSGID`. Un dossier dont l'UIDVALIDITY change est relu seul ; ses
  entrées du Purgatoire ne sont pas reportées sur les nouveaux UID.
- **Mise à la corbeille** : dossier par dossier, après contrôle de
  l'UIDVALIDITY et de la taille de chaque message ; `UID MOVE` si le serveur
  l'annonce, sinon `UID COPY` + `\Deleted` + `UID EXPUNGE` ciblé (UIDPLUS).
- **Plus de catégories ni de libellés Gmail**, ni de lien « Ouvrir dans
  Gmail ».
- Dossier de données (`purgatorius-imap`) et entrée du trousseau
  (`Purgatorius IMAP`) distincts : les deux applications cohabitent.

Testé contre Dovecot 2.3 (celui de Mailu) : synchronisation de tous les
dossiers, rattrapage CONDSTORE, mise à la corbeille par `UID MOVE`.

## Téléchargement

Les binaires sont publiés sur la page des
[releases](https://github.com/louis49/purgatorius/releases) :

| Système | Fichier |
|---|---|
| macOS 13 et plus (Apple Silicon et Intel) | `Purgatorius-macos.dmg` |
| Windows (x86-64) | `purgatorius-windows-amd64.exe` |
| Windows (ARM64) | `purgatorius-windows-arm64.exe` |
| Linux (x86-64) | `purgatorius-linux-amd64.tar.gz` |
| Linux (ARM64) | `purgatorius-linux-arm64.tar.gz` |

Chaque release fournit aussi `SHA256SUMS`, les sommes de contrôle des
fichiers, calculées par la CI qui les a compilés. Pour vérifier un
téléchargement, dans le dossier où se trouvent le fichier et `SHA256SUMS` :

    shasum -a 256 --ignore-missing -c SHA256SUMS      # macOS
    sha256sum --ignore-missing -c SHA256SUMS          # Linux
    Get-FileHash .\purgatorius-windows-amd64.exe      # Windows (PowerShell), à comparer à la ligne du fichier

## Applications non signées : lever la protection de l'OS

Les binaires **ne sont ni signés ni notarisés**. Chaque système bloque donc
l'application au premier lancement, le temps que vous l'autorisiez
explicitement.

### macOS

Ouvrir `Purgatorius-macos.dmg`, puis glisser **Purgatorius** sur le raccourci
**Applications** dans la fenêtre qui s'affiche. L'application est universelle
(Mac Intel et Apple Silicon) et demande macOS 13 ou plus récent.

Téléchargée depuis Internet, elle est mise en quarantaine : au premier
lancement, macOS refuse de l'ouvrir. Deux voies :

- **Interface** : aller dans **Réglages Système > Confidentialité et
  sécurité**, section « Sécurité », puis **« Ouvrir quand même »**, et
  confirmer. (Depuis macOS 15, le clic droit > Ouvrir ne suffit plus pour une
  application non notarisée.)
- **Terminal** : retirer l'attribut de quarantaine de l'application copiée,
  puis la lancer normalement.

      xattr -dr com.apple.quarantine /Applications/Purgatorius.app

### Windows

SmartScreen affiche « Windows a protégé votre ordinateur ». Cliquer sur
**« Informations complémentaires »**, puis **« Exécuter quand même »**.

Alternative : clic droit sur le `.exe` > **Propriétés** > cocher
**« Débloquer »** en bas de l'onglet Général > Appliquer. Ou en PowerShell :

    Unblock-File .\purgatorius-windows-amd64.exe   # ou purgatorius-windows-arm64.exe

L'application s'affiche avec le moteur WebView2 de Microsoft, présent de base
sur Windows 10 et 11. S'il manque (certaines éditions LTSC, Server ou « N »),
il faut l'installer : Wails le propose au premier lancement, avec une
connexion Internet.

### Linux

Aucune notarisation. L'archive (`purgatorius-linux-amd64.tar.gz` ou
`purgatorius-linux-arm64.tar.gz` selon l'architecture) contient le binaire, un
lanceur et une icône ; installation pour l'utilisateur courant :

    tar -xzf purgatorius-linux-amd64.tar.gz            # ou purgatorius-linux-arm64.tar.gz
    install -Dm755 purgatorius/purgatorius         ~/.local/bin/purgatorius
    install -Dm644 purgatorius/purgatorius.png     ~/.local/share/icons/hicolor/512x512/apps/purgatorius.png
    install -Dm644 purgatorius/purgatorius.desktop ~/.local/share/applications/purgatorius.desktop

Purgatorius apparaît alors dans le lanceur d'applications (ou :
`~/.local/bin/purgatorius`).

Le binaire s'appuie sur les bibliothèques du système pour sa fenêtre (GTK 3,
WebKitGTK 4.1). Il est construit pour Ubuntu 22.04 et suivantes, Debian 12 et
suivantes. Paquets nécessaires :

    sudo apt install libgtk-3-0 libwebkit2gtk-4.1-0

## Compiler depuis les sources

Purgatorius est une application [Wails](https://wails.io) v2 : le front (Vue 3
et Vite) est construit puis embarqué dans le binaire Go par `wails build`.

Prérequis :

- [Go](https://go.dev) (version dans [go.mod](go.mod)) et [Node.js](https://nodejs.org) 22 ou plus récent ;
- le CLI Wails : `go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1` ;
- Linux : `sudo apt install build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` ;
- macOS : les outils en ligne de commande Xcode (`xcode-select --install`).

`wails doctor` vérifie l'installation. Puis :

    git clone https://github.com/louis49/purgatorius
    cd purgatorius
    wails dev                                    # développement (rechargement à chaud)
    wails build                                  # macOS, Windows
    wails build -tags webkit2_41                 # Linux (WebKitGTK 4.1)
    wails build -platform darwin/universal       # macOS Intel + Apple Silicon
    scripts/dmg.sh Purgatorius-macos.dmg         # macOS : image disque
    go test ./...                                # tests (Linux : -tags webkit2_41)

Le résultat est dans `build/bin/`.

Pour vérifier un thème sans changer celui du système, la variable
`PURGATORIUS_THEME` (`clair` ou `sombre`) force l'apparence de l'app :

    open --env PURGATORIUS_THEME=clair build/bin/Purgatorius.app   # macOS
    PURGATORIUS_THEME=sombre build/bin/purgatorius                 # Linux

## Soutenir le projet

Le projet est gratuit et libre. Si vous souhaitez le soutenir :

- [PayPal](https://www.paypal.com/donate/?hosted_button_id=B8NGNPFGK69BY)
- [Buy Me a Coffee](https://www.buymeacoffee.com/louis49github)

## Licence

AGPL-3.0-or-later. Voir [LICENSE](LICENSE).
