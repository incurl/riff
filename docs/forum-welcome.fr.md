# Bienvenue — ce forum est un portage Go de Flarum

Bonjour, et bienvenue sur le premier message.

Si vous avez déjà utilisé un forum Flarum, vous serez en terrain connu : la même mise en page, la même zone de rédaction, les mêmes notifications, les mêmes raccourcis clavier. C'est volontaire — le front-end ici **est** celui de Flarum.

Ce qui diffère, c'est tout ce qu'il y a derrière.

## Ce que « un portage Go » veut dire

Flarum est une application PHP. Ce forum conserve le client de Flarum et réécrit son serveur de zéro en Go, en réimplémentant le contrat JSON:API de Flarum 2.x — les mêmes URL, les mêmes formes de ressources, la même sémantique de relations et d'`included` — de sorte que le front-end non modifié ne fait pas la différence.

Le résultat :

- **Un seul binaire.** Pas de PHP, pas de Composer, pas de règles de réécriture, pas de mise à jour d'extension qui casse à la première montée de version mineure de PHP.
- **Un seul processus.** HTTP, WebSocket, la file de tâches en arrière-plan et l'envoi de courriels vivent dans le même programme.
- **SQLite par défaut.** Postgres et S3 sont pris en charge, mais une petite communauté peut tourner sur un fichier et un conteneur.
- **Le même modèle de données.** Discussions, messages, groupes, permissions, étiquettes, notifications et préférences gardent les noms et le sens de Flarum, parce que le front-end les lit par leur nom.

Le compromis mérite d'être dit clairement : c'est une réimplémentation, pas une couche de compatibilité. Les extensions écrites en PHP ne tournent pas ici. Une extension Flarum n'arrive que si quelqu'un la porte, donc le catalogue ci-dessous est le catalogue — et les manques sont réels, nommés et listés.

## Comment lire les barres de complétude

Les barres mesurent **la part de la surface visible de l'extension amont qui est présente**, pas des lignes de code. Chaque manque est nommé dans les notes, et « manquant » signifie volontairement absent, pas cassé.

| Barre | Signification |
| --- | --- |
| ●●●●● | Complet — la surface amont est là |
| ●●●●○ | Proche — l'essentiel fonctionne ; un ajout nommé est absent |
| ●●●○○ | Partiel — le cœur fonctionne, de vraies surfaces sont absentes |
| ●●○○○ | Début — une partie, pas l'ensemble |
| ○○○○○ | Non porté |

## Le cœur du forum

| Fonction | Complétude | Notes |
| --- | --- | --- |
| Discussions | ●●●●● | Listes, tris `latest` / `newest` / `oldest` / `top`, filtrage par étiquette, URL à slug, épinglées en tête, masquer, renommer, supprimer, pagination « charger plus » |
| Messages | ●●●●● | Répondre, modifier, masquer, supprimer, le fil de messages, messages d'événement (« renommée », « étiquettes modifiées »), pièces jointes, likes, votes |
| Comptes et groupes | ●●●●● | Le modèle de groupes de Flarum — membre, modérateur, administrateur — et des préférences par compte |
| Permissions | ●●●●● | Permissions par groupe, permissions restreintes à une étiquette, politiques de propriété, et les fenêtres `allow_*` (« reply », « 10 », « -1 ») |
| Notifications | ●●●●○ | Boîte de réception, pastille de non-lus, préférences par type, un canal e-mail ; cinq types sont produits (`postLiked`, `discussionTagged`, `mentionedInPost`, `userMentioned`, `commentOnPost`) |
| Temps réel | ●●●●● | Nouveaux messages en direct, liste de discussions en direct, notifications en direct et présence « N personnes consultent » — poussés par WebSocket, jamais par sondage |
| Recherche | ●●○○○ | Recherche de discussions et d'étiquettes depuis la barre de recherche. Pas de recherche d'utilisateurs, pas d'index de recherche séparé |
| Panneau d'administration | ●●●●○ | Général, apparence, courriel, permissions, ordre des groupes, file de tâches, statistiques, sitemap, étiquettes, rangs, ainsi que la liste des utilisateurs et l'interrupteur d'extension. La liste des utilisateurs est une page plate — sa recherche et son tri ne sont pas appliqués |
| SEO | ●●○○○ | Un vrai `sitemap.xml`, des jeux de sitemaps et un `robots.txt` ; mais le HTML est une coquille d'amorçage, sans contenu de discussion rendu côté serveur |

## Extensions first-party

| Extension | Amont | Complétude | Notes — ce qui est là, ce qui ne l'est pas |
| --- | --- | --- | --- |
| Étiquettes | `flarum/tags` | ●●●●○ | Hiérarchie, réorganisation par glisser-déposer, étiquettes primaires et secondaires, étiquettes restreintes avec permissions limitées, pages d'étiquette avec tri par défaut propre, sélecteur dans la zone de rédaction, contrôle « modifier les étiquettes », gambit de recherche `tag:`, page d'arborescence côté administration. *Non porté :* l'ancienne API `app.tagList`, l'option « étiquettes sur la page d'accueil » |
| Likes | `flarum/likes` | ●●●●○ | Aimer et retirer son like, compteurs, politique `like_own_post`, notifications, et la ligne de préférence. *Non porté :* la ligne « aimé par » sous un message, la fenêtre des personnes qui aiment, l'onglet de profil |
| Mentions | `flarum/mentions` | ●●●○○ | `@username` est enregistré, le compte mentionné est notifié, et `mentionedBy` fonctionne. *Non porté :* l'autocomplétion de la zone de rédaction, la forme entre guillemets `@"Nom affiché"`, les mentions de message / groupe / étiquette, la fenêtre « mentionné par » |
| Verrouillage | `flarum/lock` | ●●●●○ | Verrouille une discussion, avec la permission de modérateur et la possibilité pour un modérateur de répondre malgré tout. *Non porté :* le message d'événement « X a verrouillé cette discussion » et la notification |
| Épinglage | `flarum/sticky` | ●●●●○ | Épingle une discussion et respecte les règles de tri de l'amont — tri par défaut, toujours sur une page d'étiquette, configurable sur la page de toutes les discussions. *Non porté :* l'épinglage limité aux non-lus (il n'y a pas de table d'état de lecture), l'extrait du premier message, le message d'événement |
| Suspension | `flarum/suspend` | ●●●●○ | Suspendre avec une raison, un message et une date de fin ; un compte suspendu est traité comme un invité partout ; l'avis de suspension s'affiche au démarrage. *Non porté :* les notifications de suspension |
| Markdown | `flarum/markdown` | ●●●●○ | Le moteur Markdown propre au forum, avec tableaux, listes de tâches, barré, `||spoiler||` et une barre d'outils de rédaction. Le HTML brut est échappé volontairement. *Pas identique à :* l'analyseur Litedown de l'amont |
| Pièces jointes | `fof/upload` | ●●●●○ | Téléversement, rattachement à un message, téléchargement, bibliothèque partagée, masquage et suppression avec contrôle de propriété, chaque attribut lu par le front-end, et les permissions `fof-upload.*`. *Non porté :* vignettes, filigrane, redimensionnement côté serveur, liste blanche de types MIME, page de gestion des médias |
| Sondages | `fof/polls` | ●●●○○ | Sondages de discussion, votes simples et multiples, visibilité des votants, et création depuis la zone de rédaction ou depuis un message. *Non porté :* sondages globaux, groupes de sondages, options image, publication programmée, brouillons, annuaire des sondages |
| Gamification | `fof/gamification` | ●●●○○ | Votes positifs et négatifs, rangs avec éditeur d'administration, classement calculé par métrique et période, page de classement liée depuis la barre latérale, et les attributs vote / rang / points. *Non porté :* notifications de vote, évolution et mises en avant, vote limité par étiquette, groupes attribués automatiquement, tri par tendance, fenêtre des votants |
| Statistiques | `fof/statistics` | ●●●●○ | Totaux et une série sur 30 jours derrière un point d'accès réservé aux administrateurs, avec un widget de tableau de bord et un graphique en ligne. *Non porté :* l'export PNG |
| Sitemap | `fof/sitemap` | ●●●●○ | Un index de sitemap, les listes d'URL par jeu, `robots.txt`, la visibilité « seulement ce qu'un invité peut ouvrir », une reconstruction en cache planifiée, et une page d'administration. *Non porté :* les entrées pour `fof/pages`, qui n'existe pas ici |

## Langues

| Paquet de langue | Complétude | Notes |
| --- | --- | --- |
| English | ●●●●● | La langue source |
| 简体中文 (`zh-Hans`) | ●●●●● | Un catalogue fourni pour chaque extension servie par ce portage |
| Français (`fr`) | ●●●●● | Idem |

Le sélecteur de langue apparaît quand plusieurs locales sont installées ; le choix du compte l'emporte, celui d'un invité est mémorisé dans un cookie, et l'administrateur définit la langue par défaut.
## Ce qui est délibérément absent

Pas « pas encore » — *absent*, et voici pourquoi :

- **Les extensions PHP.** Rien de ce qui est écrit en PHP pour Flarum ne tourne ici. Chacune demande un portage.
- **Les signalements (flags).** Non implémentés.
- **Les brouillons.** Non implémentés.
- **Les discussions privées.** Non implémentées.
- **Les abonnements (résumés par e-mail).** Non implémentés. C'est la dernière extension first-party de Flarum encore manquante ; tout le reste du tableau ci-dessus est là.
- **Le rendu côté serveur.** La page que vous chargez est une coquille d'amorçage, donc un aperçu de lien montre le forum et non la discussion. C'est le sitemap qui rend le contenu trouvable.

## Entrez, je vous en prie

Les invités peuvent tout lire. Pour publier, répondre, réagir ou suivre une discussion, il vous faut un compte — l'inscription prend un instant, et elle est gratuite.

Une fois dedans :

- **Présentez-vous.** Dites-nous ce que vous faites, ce que vous échantillonnez, ce sur quoi vous bloquez. Un forum avec un seul message est une chose triste.
- **Posez la question évidente.** Celle dont vous pensez que tout le monde la connaît déjà. C'est la question la plus utile qu'un forum reçoive.
- **Montrez ce que vous avez fait.** Un beat, un patch, un pack de samples, un échec.

## Dites-nous ce que vous voulez, et ce qui casse

Ce forum est en développement actif, et le tableau ci-dessus en est l'état honnête. C'est aussi le meilleur moment pour dire ce dont vous avez besoin, parce que combler les manques coûte moins cher maintenant.

**Envies.** Si une fonction du tableau est celle que vous utiliseriez vraiment, dites-le — et dites ce que vous en feriez. « Les sondages, parce que je veux choisir le thème du prochain pack de samples » vaut mieux qu'un décompte de votes, parce que cela nous dit quelle surface manquante vaut la peine d'être portée en premier.

**Bugs.** Si quelque chose semble faux, ne fait rien ou renvoie une erreur, dites-le. Les rapports corrigés le plus vite contiennent :

- l'**URL** où vous étiez, et l'étape exacte qui a cassé les choses ;
- ce que vous **attendiez** et ce qui s'est réellement **passé** ;
- si vous étiez **connecté**, et sous quel compte ;
- votre **navigateur et votre appareil** ;
- une **capture d'écran**, si la page semblait fausse plutôt que d'échouer franchement.

Une page non routée ici répond avec la coquille du forum plutôt qu'avec une erreur, donc « le bouton ne fait rien » est une information réellement utile — cela signifie en général qu'une requête est allée quelque part qui n'existe pas encore, ce qui est invisible de l'extérieur.

**Tickets.** Si c'est plus qu'un bug — une extension manquante, un comportement qui ne correspond pas à Flarum, un point de fond sur lequel vous n'êtes pas d'accord — ouvrez un sujet et exposez votre argument. Le code est public : [github.com/incurl/riff](https://github.com/incurl/riff), et un ticket là-bas est aussi le bienvenu.

## Une dernière chose

Presque rien de tout cela n'a été écrit par un comité, et rien n'est terminé. Les ●●●●● sont les parties dont quelqu'un a eu besoin et qu'il a construites. Les ○○○○○ sont celles dont personne n'a encore eu besoin.

Si vous en voulez une, c'est comme ça que ça commence.

Bienvenue à bord.


---

*Ce message existe aussi en [English](forum-welcome.md) et en [简体中文](forum-welcome.zh-Hans.md).*
