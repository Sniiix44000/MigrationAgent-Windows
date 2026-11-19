# API de pilotage

Le MVP expose deux lectures sur `127.0.0.1:8765`, après lancement explicite de `migrationagent serve`. Les requêtes portent l’en-tête `Authorization: Bearer <jeton>`. Le jeton est fourni au processus par `MIGRATION_AGENT_API_TOKEN`. Les réponses portent `Cache-Control: no-store`.

| Méthode et route | Réponse |
| --- | --- |
| `GET /v1/health` | `200` avec `{"status":"ok"}` si le processus répond. |
| `GET /v1/inventory` | `200` avec l’inventaire courant au schéma v1. Une section indisponible est signalée dans `issues`. |

Une requête sans jeton valide reçoit `401 unauthorized`. Pendant une collecte, une autre demande d’inventaire reçoit `503 inventory_busy` et un en-tête `Retry-After`. Un délai dépassé donne `504 inventory_timeout`. Une collecte impossible renvoie `500 inventory_collection_failed`. Ces erreurs utilisent un objet JSON avec la clé `code`. Les détails du fournisseur sont écrits dans le journal local, car l’inventaire contient des informations sur le réseau, les logiciels et le stockage du serveur.

## Pilotage Web ultérieur

Le futur contrôleur exposera une API HTTPS authentifiée à l’interface Web. L’agent devra s’authentifier auprès du contrôleur sur un canal de gestion distinct du transfert de blocs. L’interface Web accédera aux fonctions d’inventaire, de précopie et de bascule via ce contrôleur.

Les longues opérations seront des tâches asynchrones identifiées et consultables par état. Les autorisations de lecture, de démarrage d’une précopie et de validation d’une bascule devront être distinctes. Les demandes réessayées devront conserver un identifiant stable pour éviter les doubles lancements. La bascule restera une action explicite avec journal d’audit et vérification des préconditions.

[Schéma de l’inventaire v1](../src/inventory/inventory-v1.schema.json)
