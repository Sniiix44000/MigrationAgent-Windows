# Banc CBT Rust

Le binaire compare une image de base et une image finale par blocs de 1 Mio,
puis détecte les changements oubliés par une carte candidate. `qualify` lit
deux images RAW et écrit un rapport JSON sur stdout; son code de sortie est
non nul si la carte omet un bloc ou si les entrées sont invalides. Le rapport
`candidateSourceBytes` estime les octets source qu'un delta lirait; le mode
`qualify` lui-même lit intégralement les deux images pour établir la vérité
terrain. Son mode
`emit-map` écrit le format JSON version 1 consommé par
`internal/replication.CBTMap`. Les pages sont écrites en flux de 64 Mio, avec
une plage `changed` par bloc candidat. Les checkpoints Windows indiquent ici
des assertions fournies par l’appelant : cette commande ne prouve ni la
continuité d’un pilote ni un arrêt propre.

```powershell
cargo run --manifest-path .\rust-cbt-lab\Cargo.toml -- qualify `
  .\base.raw .\current.raw 1048576,3145728

cargo run --manifest-path .\rust-cbt-lab\Cargo.toml -- emit-map `
  00112233445566778899aabbccddeeff `
  00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff `
  base-001 final-002 10737418240 512 1048576,2097152 .\windows-cbt-map.json
```

Les offsets doivent être alignés sur 1 Mio. Le GUID, le SHA-256, la taille et
la taille de secteur doivent correspondre à la génération de base vérifiée.
Le consommateur Go vérifie ensuite les checkpoints, la continuité, l’arrêt
propre, la couverture complète de la carte et les empreintes indépendantes.
Le générateur refuse toute carte supérieure à 64 Mio, limite du consommateur
Go, et supprime le fichier incomplet en cas d'erreur. Une carte dense peut donc
dépasser cette limite même pour un disque de 10 To.
