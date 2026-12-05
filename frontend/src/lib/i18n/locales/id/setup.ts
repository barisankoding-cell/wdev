import type { WidenStrings } from '../../types.js';
import type { setupEn } from '../en/setup.js';

export const setupId: WidenStrings<typeof setupEn> = {
	title: 'Instalasi, Preset Mode & Komponen',
	modeBadgePrefix: 'Mode:',
	subtitleVps: 'Preset dan daftar komponen disesuaikan untuk server Full VPS (Hosting, PowerDNS, & Mail Server).',
	subtitleEdge: 'Preset dan daftar komponen disesuaikan untuk node Edge Gateway lewat NetBird Tunnel.',
	subtitleLocal: 'Preset dan daftar komponen disesuaikan untuk mesin Lokal Standalone tanpa PowerDNS maupun Mail Server.',
	subtitleWinDev: 'Preset dan komponen modular disesuaikan untuk lingkungan Windows Development.',
	switchModeBtn: 'Ganti Mode',
	checkingBtn: 'Memeriksa...',
	checkInstalledBtn: 'Periksa Terpasang',
	openTerminalBtn: 'Live Terminal',
	cardTitle: 'Setup Mode {mode} & Komponen Modular',
	cardDesc:
		'Pilih preset siap pakai untuk instalasi cepat, atau buka Komponen Modular untuk mencari, memfilter, dan menyesuaikan versi.',
	scanningBadge: 'Memindai komponen...',
	installedSummaryBadge: '{installed}/{total} terpasang',
	tabs: {
		ariaLabel: 'Bagian halaman setup',
		presets: 'Preset Cepat',
		modular: 'Komponen Modular',
		history: 'Riwayat Runner'
	},
	presetHeading: 'Preset Siap Pakai ({mode})',
	presetSubheading:
		'Memasang komponen yang belum terpasang dalam preset, atau muat ke Komponen Modular untuk menyesuaikan pilihan dan versi.',
	presetCompleteBadge: 'Lengkap',
	presetInstalledRatio: '{installed}/{total} terpasang',
	presetActiveInModular: 'Terpilih di Modular',
	presetMoreChips: '+{count} lainnya',
	presetLessChips: 'Ringkas',
	installPresetAria: 'Pasang preset {title}',
	reinstallPresetBtn: 'Pasang Ulang Preset',
	installMissingPresetBtn: 'Pasang ({count} Belum Terpasang)',
	installPresetBtn: 'Pasang Preset',
	selectModularAria: 'Sesuaikan komponen preset {title} di daftar modular',
	selectInModularBtn: 'Sesuaikan',
	completingPresetLabel: 'Melengkapi Preset {title}',
	presetTaskLabel: 'Preset {title}',
	modularTitle: 'Daftar Komponen Modular',
	modularCountShown: 'Menampilkan {shown} dari {total} komponen',
	modularSearchPlaceholder: 'Cari komponen (mis. php, docker, ssl)...',
	modularSearchAria: 'Cari komponen modular',
	modularClearSearch: 'Reset filter',
	modularNoMatch: 'Tidak ada komponen yang cocok dengan pencarian atau filter saat ini.',
	modularStatusAll: 'Semua',
	modularStatusMissing: 'Belum Terpasang',
	modularStatusInstalled: 'Terpasang',
	modularEmptyHint: 'Centang komponen untuk instalasi sekaligus, atau pasang satu per satu.',
	modularMatchedPreset: '{total} terpilih sesuai preset {title} ({installed} sudah terpasang, {missing} baru).',
	modularSelectedSummary: '{total} terpilih ({installed} sudah terpasang, {missing} belum terpasang).',
	modularTaskTitle: 'Instalasi Modular ({count} Komponen)',
	filterModeBtn: 'Filter Mode {mode}',
	allComponentsBtn: 'Semua Mode (+{count})',
	selectMissingBtn: 'Pilih Belum Terpasang ({count})',
	noMissingBtn: 'Semua Terpasang',
	installNewBtn: 'Pasang {count} Baru',
	reinstallAllBtn: 'Pasang Ulang Semua ({count})',
	updateReinstallBtn: 'Perbarui / Pasang Ulang ({count})',
	updateReinstallTask: 'Perbarui / Pasang Ulang ({count} Komponen)',
	installSelectedBtn: 'Pasang Terpilih',
	selectedCountLabel: '{count} terpilih',
	installedBadgeVer: 'Terpasang · {ver}',
	installedVariantVer: 'Terpasang · {variant} ({ver})',
	installedVariantOnly: 'Terpasang · {variant}',
	versionAria: 'Versi {label}',
	versionPrefix: 'Versi: {ver}',
	variantPrefix: 'Mode: {ver}',
	autoLatest: 'Otomatis / Terbaru',
	dockerConfigAria: 'Konfigurasi Docker Daemon',
	sccacheStatsAria: 'Lihat statistik cache compiler Sccache',
	sccacheStatsBtn: 'Statistik',
	installOnlyAria: '{action} {label} saja',
	reinstallVerb: 'Pasang ulang',
	installVerb: 'Pasang',
	reinstallOnlyBtn: 'Pasang Ulang',
	installOnlyBtn: 'Pasang',
	fullSetupTitle: 'Instalasi Workstation Lengkap (Full Auto Setup - 14 Langkah)',
	fullSetupBadge: 'Bundel Workstation Lokal',
	fullSetupProgressBadge: '{installed}/14 terpasang',
	fullSetupDescVps:
		'Bundel lingkungan workstation lengkap (Android SDK, Flutter, Local SSL mkcert, Zsh, PostgreSQL 16). Untuk server produksi VPS disarankan memakai Preset Mode VPS di atas.',
	fullSetupDescEdge:
		'Bundel lingkungan workstation lengkap (Android SDK, Flutter, Local SSL mkcert, Zsh, PostgreSQL 16). Untuk node Edge umumnya lebih cocok memakai Preset Mode Edge di atas.',
	fullSetupDescDefault:
		'Menyiapkan seluruh lingkungan pengembangan Linux secara idempoten (Node 22, Java 21, PostgreSQL 16, PHP 8.4, SDK mobile, web stack, Zsh).',
	fullSetupToggleShow: 'Lihat 14 langkah',
	fullSetupToggleHide: 'Tutup 14 langkah',
	runFullSetupBtn: 'Jalankan Instalasi Lengkap',
	historyTitle: 'Riwayat Eksekusi Runner',
	historyDesc: 'Catatan tugas instalasi, switch runtime, dan perbaikan sistem terakhir.',
	historyTableAria: 'Tabel Riwayat Tugas Control Plane',
	taskCol: 'Tugas',
	statusCol: 'Status',
	startedAtCol: 'Waktu Mulai',
	logCol: 'Log',
	noHistory: 'Belum ada riwayat tugas yang terekam.',
	viewLogBtn: 'Lihat Log',
	historyItemLabel: 'riwayat tugas',
	logDialogDefaultTitle: 'Detail Log Tugas',
	logDialogStatus: 'Status: {status} · {time}',
	logDialogEmpty: '(Log kosong)',
	fullSteps: {
		s1: '1. Dependensi Dasar Sistem',
		s2: '2. Node.js LTS (v22)',
		s3: '3. Rust + Mold + Sccache',
		s4: '4. Golang Stabil Terbaru',
		s5: '5. OpenJDK Java (JDK 21)',
		s6: '6. Android SDK & CLI Tools',
		s7: '7. Flutter SDK Stable',
		s8: '8. PostgreSQL Server (v16)',
		s9: '9. Redis / Valkey Server',
		s10: '10. Nginx Web Server',
		s11: '11. PHP & FPM (v8.4)',
		s12: '12. Composer Package Manager',
		s13: '13. Local SSL (mkcert CA)',
		s14: '14. Oh My Zsh & Powerlevel10k'
	},
	categories: {
		core: {
			title: 'Core & Build Tools',
			description: 'Runtime bahasa pemrograman dan compiler inti.'
		},
		webDb: {
			title: 'Hosting Web & Database',
			description: 'Stack server web, PHP, SSL, container, dan penyimpanan data.'
		},
		mobile: {
			title: 'Mobile & SDKs',
			description: 'Toolkit pengembangan aplikasi Android dan cross-platform.'
		},
		networkWorkspace: {
			title: 'Jaringan, Mail & Workspace',
			description: 'Layanan tunnel, VPN mesh, DNS, mail server, shell, dan Orca ADE.'
		}
	},
	items: {
		base: { label: 'Dependensi Dasar', description: 'Paket sistem esensial, build tools, curl, dan git.' },
		git: { label: 'Git (MinGit)', description: 'Git CLI portabel & credential helper untuk Windows.' },
		node: { label: 'Node.js LTS', description: 'Runtime JavaScript/TypeScript dengan npm dan pnpm.' },
		go: { label: 'Golang', description: 'Compiler dan toolchain Go rilis stabil terbaru.' },
		rust: { label: 'Rust Toolchain & Mold', description: 'Rustup, Cargo, dan linker Mold berkecepatan tinggi.' },
		python: { label: 'Python', description: 'Interpreter Python multi-versi lengkap dengan pip dan venv.' },
		java: { label: 'OpenJDK Java', description: 'JDK LTS untuk service backend dan tooling Android.' },
		nginx: { label: 'Nginx Web Server', description: 'Web server dan reverse proxy berkinerja tinggi.' },
		php: { label: 'PHP & PHP-FPM', description: 'Runtime PHP, ekstensi web, dan service manager PHP-FPM.' },
		composer: { label: 'Composer', description: 'Manajer dependensi resmi untuk PHP & framework web.' },
		ssl: { label: 'Local SSL (mkcert)', description: 'Sertifikat HTTPS lokal tepercaya untuk domain dev (.test/.local).' },
		postgres: { label: 'PostgreSQL Server', description: 'Database relasional siap produksi dan pengembangan.' },
		redis: { label: 'Redis / Valkey Cache', description: 'Penyimpanan cache memori dan antrean kerja cepat.' },
		docker: {
			label: 'Docker Engine & Compose v5',
			description: 'Container runtime Docker & plugin Compose v5 dari repositori resmi Docker.'
		},
		android: { label: 'Android SDK & Tools', description: 'Command-line tools, platform-tools, and build-tools.' },
		'android-avd': {
			label: 'Android AVD & Emulator',
			description: 'Android Emulator dan System Image untuk menjalankan perangkat virtual.'
		},
		flutter: { label: 'Flutter SDK', description: 'Framework UI untuk Android, Web, dan Linux desktop.' },
		netbird: {
			label: 'NetBird Mesh VPN',
			description: 'Tunnel WireGuard peer-to-peer antara node lokal dan VPS Edge Gateway.'
		},
		pdns: {
			label: 'PowerDNS Authoritative Server',
			description: 'Server DNS authoritative mandiri (SQLite3 + API 127.0.0.1:8081).'
		},
		mail: { label: 'Mail Server Stack', description: 'Stalwart Mail Server dengan webmail SnappyMail.' },
		cloudflare: { label: 'Cloudflare Tunnel', description: 'Publikasi layanan lewat tunnel terenkripsi cloudflared.' },
		zsh: { label: 'Oh My Zsh', description: 'Terminal Zsh interaktif dengan tema produktivitas.' },
		orca: {
			label: 'Orca ADE',
			description: 'Autonomous Development Environment mode Desktop GUI atau Headless Server.'
		}
	},
	variants: {
		orcaDesktop: 'Desktop GUI',
		orcaHeadless: 'Headless Server'
	},
	presets: {
		'local-dev': {
			title: 'Workstation Development Lengkap',
			badge: 'Rekomendasi Lokal',
			description:
				'Stack pengembangan lokal lengkap: Node.js, Go, Rust, Nginx, PHP, SSL lokal (mkcert), DB, dan Oh My Zsh tanpa PowerDNS/Mail.'
		},
		'local-web': {
			title: 'Web Stack & Database Lokal',
			badge: 'Hosting Dev Lokal',
			description: 'Nginx, PHP-FPM, Composer, HTTPS mkcert, PostgreSQL, dan Redis untuk proyek Laravel, WordPress, maupun PHP.'
		},
		'local-cf': {
			title: 'Web Lokal + Cloudflare Tunnel',
			badge: 'Ringan + Tunnel',
			description: 'Komponen web inti (Nginx, PHP, Composer, mkcert) dengan cloudflared untuk preview/ekspos sementara tanpa VPS.'
		},
		'local-mobile': {
			title: 'Mobile & Cross-Platform',
			badge: 'Android & Flutter',
			description: 'Lingkungan build aplikasi mobile lengkap dengan OpenJDK Java, Node.js, Android SDK, dan Flutter.'
		},
		'edge-client': {
			title: 'Edge Node Web & Database',
			badge: 'Rekomendasi Edge',
			description: 'Komponen inti Edge Client: NetBird VPN untuk tunnel ke VPS Edge Gateway, Nginx, PHP-FPM, Composer, PostgreSQL, dan Redis.'
		},
		'edge-dev': {
			title: 'Edge Workstation Developer + Tunnel',
			badge: 'Dev + Tunnel',
			description: 'Lingkungan dev lengkap (Node.js, Go, Rust, Web Stack, DB, Zsh) yang langsung terekspos via NetBird ke VPS Edge.'
		},
		'edge-lite': {
			title: 'Edge Web Ringan (Tanpa DB)',
			badge: 'Minimal Edge',
			description: 'Hanya dependensi dasar, NetBird VPN, Nginx, PHP-FPM, dan Composer bila database berada di server terpisah.'
		},
		'edge-mobile': {
			title: 'Mobile & Cross-Platform',
			badge: 'Android & Flutter',
			description: 'Toolkit build aplikasi mobile dengan OpenJDK Java, Node.js, Android SDK, dan Flutter.'
		},
		'vps-complete': {
			title: 'Full VPS Hosting (Web + DB + DNS + Mail)',
			badge: 'Rekomendasi VPS',
			description: 'Hosting VPS mandiri ala aaPanel: Nginx, PHP-FPM, Composer, PostgreSQL, Redis, PowerDNS Authoritative, dan Mail Server Stalwart.'
		},
		'vps-hosting': {
			title: 'Produksi VPS (Web + Database)',
			badge: 'Hosting Web',
			description: 'Siap melayani situs produksi PHP, Laravel, WordPress, Node/Go, dan database tanpa DNS & Mail Server lokal.'
		},
		'vps-dns-mail': {
			title: 'DNS Authoritative & Mail Server VPS',
			badge: 'PowerDNS + Mail',
			description: 'Pasang PowerDNS Authoritative lokal (port 53/8081) dan Mail Server Stalwart + Webmail SnappyMail di VPS.'
		},
		'vps-web-lite': {
			title: 'Web Server VPS Ringan (Nginx + PHP)',
			badge: 'Ringan',
			description: 'Hanya web server Nginx, PHP-FPM, dan Composer bagi VPS yang memakai managed database eksternal.'
		}
	}
};
