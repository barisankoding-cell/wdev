import type { WidenStrings } from '../../types.js';
import type { switchersEn } from '../en/switchers.js';

export const switchersId: WidenStrings<typeof switchersEn> = {
	title: 'Pengelola Multi-Versi Runtime',
	subtitle: 'Beralih versi runtime Node.js ({nodeCmd}), PHP CLI & FPM ({phpCmd}), PostgreSQL ({pgCmd}), Java OpenJDK, serta Android SDK (sdkmanager) dengan satu klik.',
	subtitleWinDev: 'Beralih versi runtime Go, Node.js, PHP, Python, PostgreSQL, serta Java OpenJDK dengan satu klik.',
	loadFailed: 'Gagal memuat daftar runtime',
	activeVersion: 'Versi Aktif:',
	configBtn: 'Config',
	switchToLabel: 'Ganti ke Versi'
};
