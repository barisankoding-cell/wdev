export const setupEn = {
	title: 'Installation, Mode Presets & Components',
	modeBadgePrefix: 'Mode:',
	subtitleVps: 'Presets and components tailored for Full VPS servers (Hosting, PowerDNS, & Mail Server).',
	subtitleEdge: 'Presets and components tailored for Edge Gateway nodes via NetBird Tunnel.',
	subtitleLocal: 'Presets and components tailored for Local Standalone machines without PowerDNS or Mail Server.',
	subtitleWinDev: 'Presets and modular components tailored for Windows Development environments.',
	switchModeBtn: 'Switch Mode',
	checkingBtn: 'Checking...',
	checkInstalledBtn: 'Check Installed',
	openTerminalBtn: 'Live Terminal',
	cardTitle: '{mode} Mode Setup & Modular Components',
	cardDesc:
		'Choose a mode preset for one-click provisioning, or switch to Modular Components to search, filter, and customize versions.',
	scanningBadge: 'Scanning components...',
	installedSummaryBadge: '{installed}/{total} installed',
	tabs: {
		ariaLabel: 'Setup sections',
		presets: 'Quick Presets',
		modular: 'Modular Components',
		history: 'Runner History'
	},
	presetHeading: 'Ready-to-Use Presets ({mode})',
	presetSubheading:
		'Installs missing components in a preset, or loads its checklist into Modular Components to customize versions.',
	presetCompleteBadge: 'Complete',
	presetInstalledRatio: '{installed}/{total} installed',
	presetActiveInModular: 'Selected in Modular',
	presetMoreChips: '+{count} more',
	presetLessChips: 'Show less',
	installPresetAria: 'Install preset {title}',
	reinstallPresetBtn: 'Reinstall Preset',
	installMissingPresetBtn: 'Install ({count} Missing)',
	installPresetBtn: 'Install Preset',
	selectModularAria: 'Customize {title} preset in modular list',
	selectInModularBtn: 'Customize',
	completingPresetLabel: 'Completing Preset {title}',
	presetTaskLabel: 'Preset {title}',
	modularTitle: 'Modular Components List',
	modularCountShown: 'Showing {shown} of {total} components',
	modularSearchPlaceholder: 'Search components (e.g. php, docker, ssl)...',
	modularSearchAria: 'Search modular components',
	modularClearSearch: 'Reset filters',
	modularNoMatch: 'No components match the current search or filter.',
	modularStatusAll: 'All',
	modularStatusMissing: 'Not Installed',
	modularStatusInstalled: 'Installed',
	modularEmptyHint: 'Check components to install in batch, or install any component individually.',
	modularMatchedPreset: '{total} selected matching preset {title} ({installed} installed, {missing} new).',
	modularSelectedSummary: '{total} selected ({installed} installed, {missing} not installed).',
	modularTaskTitle: 'Modular Installation ({count} Components)',
	filterModeBtn: 'Filter {mode} Mode',
	allComponentsBtn: 'All Modes (+{count})',
	selectMissingBtn: 'Select Missing ({count})',
	noMissingBtn: 'All Installed',
	installNewBtn: 'Install {count} New',
	reinstallAllBtn: 'Reinstall All ({count})',
	updateReinstallBtn: 'Update / Reinstall ({count})',
	updateReinstallTask: 'Update / Reinstall ({count} Components)',
	installSelectedBtn: 'Install Selected',
	selectedCountLabel: '{count} selected',
	installedBadgeVer: 'Installed · {ver}',
	installedVariantVer: 'Installed · {variant} ({ver})',
	installedVariantOnly: 'Installed · {variant}',
	versionAria: '{label} version',
	versionPrefix: 'Version: {ver}',
	variantPrefix: 'Mode: {ver}',
	autoLatest: 'Latest / Auto',
	dockerConfigAria: 'Configure Docker Daemon',
	sccacheStatsAria: 'View Sccache compiler cache statistics',
	sccacheStatsBtn: 'Stats',
	installOnlyAria: '{action} {label} only',
	reinstallVerb: 'Reinstall',
	installVerb: 'Install',
	reinstallOnlyBtn: 'Reinstall',
	installOnlyBtn: 'Install',
	fullSetupTitle: 'Complete Workstation Setup (Full Auto Setup - 14 Steps)',
	fullSetupBadge: 'Local Workstation Bundle',
	fullSetupProgressBadge: '{installed}/14 installed',
	fullSetupDescVps:
		'Bundles the full local workstation dev stack (Android SDK, Flutter, Local SSL mkcert, Zsh, PostgreSQL 16). For production VPS servers, VPS Mode Presets above are recommended.',
	fullSetupDescEdge:
		'Bundles the full local workstation dev stack (Android SDK, Flutter, Local SSL mkcert, Zsh, PostgreSQL 16). For Edge nodes, Edge Mode Presets above are usually more suitable.',
	fullSetupDescDefault:
		'Sets up the complete Linux workstation development stack idempotently (Node 22, Java 21, PostgreSQL 16, PHP 8.4, mobile SDKs, web stack, Zsh).',
	fullSetupToggleShow: 'View 14 steps',
	fullSetupToggleHide: 'Hide 14 steps',
	runFullSetupBtn: 'Run Full Setup',
	historyTitle: 'Runner Execution History',
	historyDesc: 'Recent installation, runtime switch, and system repair task records.',
	historyTableAria: 'Control Plane Task History Table',
	taskCol: 'Task',
	statusCol: 'Status',
	startedAtCol: 'Start Time',
	logCol: 'Log',
	noHistory: 'No task history recorded yet.',
	viewLogBtn: 'View Log',
	historyItemLabel: 'task history records',
	logDialogDefaultTitle: 'Task Log Details',
	logDialogStatus: 'Status: {status} · {time}',
	logDialogEmpty: '(Empty log)',
	fullSteps: {
		s1: '1. Base System Dependencies',
		s2: '2. Node.js LTS (v22)',
		s3: '3. Rust + Mold + Sccache',
		s4: '4. Latest Stable Golang',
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
			description: 'Core programming language runtimes and compilers.'
		},
		webDb: {
			title: 'Web Hosting & Databases',
			description: 'Web server stack, PHP, SSL, containers, and data stores.'
		},
		mobile: {
			title: 'Mobile & SDKs',
			description: 'Android and cross-platform app development toolkits.'
		},
		networkWorkspace: {
			title: 'Network, Mail & Workspace',
			description: 'Tunnel services, mesh VPN, DNS, mail server, shell, and Orca ADE.'
		}
	},
	items: {
		base: { label: 'Base Dependencies', description: 'Essential system packages, build tools, curl, and git.' },
		git: { label: 'Git (MinGit)', description: 'Portable Git CLI & credential helper for Windows.' },
		node: { label: 'Node.js LTS', description: 'JavaScript/TypeScript runtime with npm and pnpm.' },
		go: { label: 'Golang', description: 'Latest stable Go compiler and toolchain.' },
		rust: { label: 'Rust Toolchain & Mold', description: 'Rustup, Cargo, and high-speed Mold linker.' },
		python: { label: 'Python', description: 'Multi-version Python interpreter with pip and venv.' },
		java: { label: 'OpenJDK Java', description: 'LTS JDK for backend services and Android tooling.' },
		nginx: { label: 'Nginx Web Server', description: 'High-performance web server and reverse proxy.' },
		php: { label: 'PHP & PHP-FPM', description: 'PHP runtime, web extensions, and PHP-FPM service manager.' },
		composer: { label: 'Composer', description: 'Official dependency manager for PHP & web frameworks.' },
		ssl: { label: 'Local SSL (mkcert)', description: 'Trusted local HTTPS certificates for dev domains (.test/.local).' },
		postgres: { label: 'PostgreSQL Server', description: 'Production- and development-ready relational database.' },
		redis: { label: 'Redis / Valkey Cache', description: 'Fast in-memory cache and job queue store.' },
		docker: {
			label: 'Docker Engine & Compose v5',
			description: 'Docker container runtime & Compose v5 plugin from official Docker repository.'
		},
		android: { label: 'Android SDK & Tools', description: 'Command-line tools, platform-tools, and build-tools.' },
		'android-avd': {
			label: 'Android AVD & Emulator',
			description: 'Android Emulator and x86_64/arm64 System Image for virtual devices.'
		},
		flutter: { label: 'Flutter SDK', description: 'UI framework for Android, Web, and Linux desktop.' },
		netbird: {
			label: 'NetBird Mesh VPN',
			description: 'Peer-to-peer WireGuard tunnel between local node and VPS Edge Gateway.'
		},
		pdns: {
			label: 'PowerDNS Authoritative Server',
			description: 'Standalone authoritative DNS server (SQLite3 + API 127.0.0.1:8081).'
		},
		mail: { label: 'Mail Server Stack', description: 'Stalwart Mail Server with SnappyMail webmail.' },
		cloudflare: { label: 'Cloudflare Tunnel', description: 'Expose services via encrypted cloudflared tunnels.' },
		zsh: { label: 'Oh My Zsh', description: 'Interactive Zsh terminal with productivity themes.' },
		orca: {
			label: 'Orca ADE',
			description: 'Autonomous Development Environment in Desktop GUI or Headless server mode.'
		}
	},
	variants: {
		orcaDesktop: 'Desktop GUI',
		orcaHeadless: 'Headless Server'
	},
	presets: {
		'local-dev': {
			title: 'Complete Development Workstation',
			badge: 'Recommended Local',
			description:
				'Full local dev stack: Node.js, Go, Rust, Nginx, PHP, local SSL (mkcert), DBs, and Oh My Zsh without PowerDNS/Mail.'
		},
		'local-web': {
			title: 'Local Web Stack & Databases',
			badge: 'Local Dev Hosting',
			description: 'Nginx, PHP-FPM, Composer, mkcert HTTPS, PostgreSQL, and Redis for Laravel, WordPress, or PHP projects.'
		},
		'local-cf': {
			title: 'Local Web + Cloudflare Tunnel',
			badge: 'Lightweight + Tunnel',
			description: 'Core web components (Nginx, PHP, Composer, mkcert) with cloudflared for temporary preview/exposure without a VPS.'
		},
		'local-mobile': {
			title: 'Mobile & Cross-Platform',
			badge: 'Android & Flutter',
			description: 'Complete mobile app build environment with OpenJDK Java, Node.js, Android SDK, and Flutter.'
		},
		'edge-client': {
			title: 'Edge Node Web & Database',
			badge: 'Recommended Edge',
			description: 'Core Edge Client components: NetBird VPN to tunnel to VPS Edge Gateway, Nginx, PHP-FPM, Composer, PostgreSQL, and Redis.'
		},
		'edge-dev': {
			title: 'Edge Developer Workstation + Tunnel',
			badge: 'Dev + Tunnel',
			description: 'Complete dev environment (Node.js, Go, Rust, Web Stack, DBs, Zsh) exposed directly via NetBird to VPS Edge.'
		},
		'edge-lite': {
			title: 'Lightweight Edge Web (No DB)',
			badge: 'Minimal Edge',
			description: 'Only base dependencies, NetBird VPN, Nginx, PHP-FPM, and Composer when databases live on a separate server.'
		},
		'edge-mobile': {
			title: 'Mobile & Cross-Platform',
			badge: 'Android & Flutter',
			description: 'Mobile app build toolkit with OpenJDK Java, Node.js, Android SDK, and Flutter.'
		},
		'vps-complete': {
			title: 'Full VPS Hosting (Web + DB + DNS + Mail)',
			badge: 'Recommended VPS',
			description: 'aaPanel-style standalone VPS hosting: Nginx, PHP-FPM, Composer, PostgreSQL, Redis, PowerDNS Authoritative, and Stalwart Mail.'
		},
		'vps-hosting': {
			title: 'VPS Production (Web + Database)',
			badge: 'Web Hosting',
			description: 'Ready to serve PHP, Laravel, WordPress, Node/Go production sites and databases without local DNS & Mail Server.'
		},
		'vps-dns-mail': {
			title: 'VPS Authoritative DNS & Mail Server',
			badge: 'PowerDNS + Mail',
			description: 'Install local PowerDNS Authoritative (ports 53/8081) and Stalwart Mail Server + SnappyMail webmail on VPS.'
		},
		'vps-web-lite': {
			title: 'Lightweight VPS Web Server (Nginx + PHP)',
			badge: 'Lightweight',
			description: 'Only Nginx web server, PHP-FPM, and Composer for VPS setups using external managed databases.'
		}
	}
};
