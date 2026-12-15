'use strict';

const exactDiskSize = n => Number.isSafeInteger(n) && n > 0 ? new Intl.NumberFormat('fr-FR').format(n) + ' octets' : 'Indisponible';
function compareDiskSizes(source, target, selected) {
  const known = value => Number.isSafeInteger(value) && value > 0;
  if (!selected) return { state: 'unassigned', message: 'Aucun disque système enregistré. Associez un disque à la migration pour comparer les tailles.' };
  if (!known(source)) return { state: 'unknown', message: 'Taille du disque source indisponible. Lancez un inventaire Windows avant la précopie.' };
  if (!known(target)) return { state: 'unknown', message: 'Taille configurée du disque cible indisponible dans Proxmox.' };
  if (source === target) return { state: 'match', message: 'Les tailles configurées correspondent.' };
  const direction = target < source ? 'plus petit' : 'plus grand';
  return { state: 'mismatch', message: 'Le disque cible est ' + direction + ' de ' + exactDiskSize(Math.abs(source - target)) + '. Vérifiez le disque cible avant la précopie.' };
}
if (typeof module !== 'undefined' && module.exports) module.exports = { exactDiskSize, compareDiskSizes };
