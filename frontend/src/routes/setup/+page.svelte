<script lang="ts">
	import { onMount } from 'svelte';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as Collapsible from '#lib/components/ui/collapsible/index.js';
	import * as Dialog from '#lib/components/ui/dialog/index.js';
	import * as InputGroup from '#lib/components/ui/input-group/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Spinner } from '#lib/components/ui/spinner/index.js';
	import PaginationBar from '#lib/components/shared/PaginationBar.svelte';
	import ResponsiveTableWrapper from '#lib/components/shared/ResponsiveTableWrapper.svelte';
	import StatusBadge from '#lib/components/shared/StatusBadge.svelte';
	import { api } from '#lib/api/client.js';
	import { i18n, t } from '#lib/i18n/index.svelte.js';
	import { cp } from '#lib/stores/control-plane.svelte.js';
	import { modeStore, MODE_LABELS, type ServerMode } from '#lib/stores/mode.svelte.js';
	import type { SetupComponentStatus, TaskRecord } from '#lib/types/api.js';
	import ActivityIcon from '@lucide/svelte/icons/activity';
	import CheckIcon from '@lucide/svelte/icons/check';
	import ChevronDownIcon from '@lucide/svelte/icons/chevron-down';
	import CircleIcon from '@lucide/svelte/icons/circle';
	import FileTextIcon from '@lucide/svelte/icons/file-text';
	import HistoryIcon from '@lucide/svelte/icons/history';
	import LayersIcon from '@lucide/svelte/icons/layers';
	import PackageIcon from '@lucide/svelte/icons/package';
	import RefreshCwIcon from '@lucide/svelte/icons/refresh-cw';
	import SearchIcon from '@lucide/svelte/icons/search';
	import SettingsIcon from '@lucide/svelte/icons/settings';
	import SparklesIcon from '@lucide/svelte/icons/sparkles';
	import TerminalIcon from '@lucide/svelte/icons/terminal';
	import XIcon from '@lucide/svelte/icons/x';
	import ZapIcon from '@lucide/svelte/icons/zap';

	type SetupTab = 'presets' | 'modular' | 'history';
	type ModularStatusFilter = 'all' | 'missing' | 'installed';
	type CategoryId = 'core' | 'webDb' | 'mobile' | 'networkWorkspace';

	interface ModularItem {
		component: string;
		label: string;
		description: string;
		versions?: string[];
		defaultVersion?: string;
		isVariantSelector?: boolean;
		modes?: ServerMode[];
		winDevOnly?: boolean;
	}

	interface ModularCategory {
		id: CategoryId;
		title: string;
		description: string;
		items: ModularItem[];
	}

	interface InstallPreset {
		id: string;
		title: string;
		badge: string;
		recommended?: boolean;
		description: string;
		components: string[];
	}

	interface ResolvedStatus {
		installed: boolean;
		version: string;
		variant?: 'desktop' | 'headless';
	}

	const MAX_PRESET_CHIPS = 5;
	const TASK_PAGE_SIZE = 10;
	const TAB_TRIGGER_CLASS =
		'h-full flex-none shrink-0 whitespace-nowrap rounded-none border-0 px-2.5 py-0 text-sm font-medium focus-visible:outline-2 focus-visible:outline-ring focus-visible:-outline-offset-2 focus-visible:ring-0 data-active:text-foreground group-data-horizontal/tabs:after:inset-x-0 group-data-horizontal/tabs:after:bottom-0 group-data-horizontal/tabs:after:h-0 after:border-b-2 after:border-primary after:bg-transparent sm:px-3';

	const fullSetupSteps = $derived([
		{ component: 'base', label: t('setup.fullSteps.s1') },
		{ component: 'node', label: t('setup.fullSteps.s2') },
		{ component: 'rust', label: t('setup.fullSteps.s3') },
		{ component: 'go', label: t('setup.fullSteps.s4') },
		{ component: 'java', label: t('setup.fullSteps.s5') },
		{ component: 'android', label: t('setup.fullSteps.s6') },
		{ component: 'flutter', label: t('setup.fullSteps.s7') },
		{ component: 'postgres', label: t('setup.fullSteps.s8') },
		{ component: 'redis', label: t('setup.fullSteps.s9') },
		{ component: 'nginx', label: t('setup.fullSteps.s10') },
		{ component: 'php', label: t('setup.fullSteps.s11') },
		{ component: 'composer', label: t('setup.fullSteps.s12') },
		{ component: 'ssl', label: t('setup.fullSteps.s13') },
		{ component: 'zsh', label: t('setup.fullSteps.s14') }
	]);

	const activeMode = $derived<ServerMode>(modeStore.mode);

	const modularCategories = $derived<ModularCategory[]>([
		{
			id: 'core',
			title: t('setup.categories.core.title'),
			description: t('setup.categories.core.description'),
			items: [
				{
					component: 'base',
					label: t('setup.items.base.label'),
					description: t('setup.items.base.description')
				},
				{
					component: 'git',
					label: t('setup.items.git.label'),
					description: t('setup.items.git.description'),
					winDevOnly: true
				},
				{
					component: 'node',
					label: t('setup.items.node.label'),
					description: t('setup.items.node.description'),
					versions: ['24', '22', '20'],
					defaultVersion: '22'
				},
				{
					component: 'go',
					label: t('setup.items.go.label'),
					description: t('setup.items.go.description')
				},
				{
					component: 'rust',
					label: t('setup.items.rust.label'),
					description: t('setup.items.rust.description')
				},
				{
					component: 'python',
					label: t('setup.items.python.label'),
					description: t('setup.items.python.description'),
					versions: ['3.15', '3.14', '3.13', '3.12', '3.11'],
					defaultVersion: '3.14',
					winDevOnly: true
				},
				{
					component: 'java',
					label: t('setup.items.java.label'),
					description: t('setup.items.java.description'),
					versions: ['25', '21', '17'],
					defaultVersion: '21'
				}
			]
		},
		{
			id: 'webDb',
			title: t('setup.categories.webDb.title'),
			description: t('setup.categories.webDb.description'),
			items: [
				{
					component: 'nginx',
					label: t('setup.items.nginx.label'),
					description: t('setup.items.nginx.description')
				},
				{
					component: 'php',
					label: t('setup.items.php.label'),
					description: t('setup.items.php.description'),
					versions: ['8.4', '8.3', '8.2', '8.1'],
					defaultVersion: '8.4'
				},
				{
					component: 'composer',
					label: t('setup.items.composer.label'),
					description: t('setup.items.composer.description')
				},
				{
					component: 'ssl',
					label: t('setup.items.ssl.label'),
					description: t('setup.items.ssl.description'),
					modes: ['local', 'edge']
				},
				{
					component: 'postgres',
					label: t('setup.items.postgres.label'),
					description: t('setup.items.postgres.description'),
					versions: ['18', '17', '16'],
					defaultVersion: '18'
				},
				{
					component: 'redis',
					label: t('setup.items.redis.label'),
					description: t('setup.items.redis.description')
				},
				{
					component: 'docker',
					label: t('setup.items.docker.label'),
					description: t('setup.items.docker.description')
				}
			]
		},
		{
			id: 'mobile',
			title: t('setup.categories.mobile.title'),
			description: t('setup.categories.mobile.description'),
			items: [
				{
					component: 'android',
					label: t('setup.items.android.label'),
					description: t('setup.items.android.description'),
					modes: ['local', 'edge']
				},
				{
					component: 'android-avd',
					label: t('setup.items.android-avd.label'),
					description: t('setup.items.android-avd.description'),
					versions: ['37.0;google_apis_playstore', '37.0;google_apis', '36;google_apis_playstore', '36;google_apis', '35;google_apis_playstore', '35;google_apis', '35;default', '34;google_apis_playstore', '34;google_apis'],
					defaultVersion: '35;google_apis_playstore',
					modes: ['local', 'edge']
				},
				{
					component: 'flutter',
					label: t('setup.items.flutter.label'),
					description: t('setup.items.flutter.description'),
					modes: ['local', 'edge']
				}
			]
		},
		{
			id: 'networkWorkspace',
			title: t('setup.categories.networkWorkspace.title'),
			description: t('setup.categories.networkWorkspace.description'),
			items: [
				{
					component: 'netbird',
					label: t('setup.items.netbird.label'),
					description: t('setup.items.netbird.description'),
					modes: ['edge']
				},
				{
					component: 'pdns',
					label: t('setup.items.pdns.label'),
					description: t('setup.items.pdns.description'),
					modes: ['vps']
				},
				{
					component: 'mail',
					label: t('setup.items.mail.label'),
					description: t('setup.items.mail.description'),
					modes: ['vps']
				},
				{
					component: 'cloudflare',
					label: t('setup.items.cloudflare.label'),
					description: t('setup.items.cloudflare.description')
				},
				{
					component: 'zsh',
					label: t('setup.items.zsh.label'),
					description: t('setup.items.zsh.description'),
					versions: ['powerlevel10k', 'agnoster', 'robbyrussell'],
					defaultVersion: 'powerlevel10k'
				},
				{
					component: 'orca',
					label: t('setup.items.orca.label'),
					description: t('setup.items.orca.description'),
					versions: ['headless', 'desktop'],
					defaultVersion: activeMode === 'local' ? 'desktop' : 'headless',
					isVariantSelector: true
				}
			]
		}
	]);

	const presetsByMode = $derived<Record<ServerMode, InstallPreset[]>>({
		local: [
			{
				id: 'local-dev',
				title: t('setup.presets.local-dev.title'),
				badge: t('setup.presets.local-dev.badge'),
				recommended: true,
				description: t('setup.presets.local-dev.description'),
				components: ['base', 'node', 'go', 'rust', 'nginx', 'php', 'composer', 'ssl', 'postgres', 'redis', 'zsh']
			},
			{
				id: 'local-web',
				title: t('setup.presets.local-web.title'),
				badge: t('setup.presets.local-web.badge'),
				description: t('setup.presets.local-web.description'),
				components: ['base', 'nginx', 'php', 'composer', 'ssl', 'postgres', 'redis']
			},
			{
				id: 'local-cf',
				title: t('setup.presets.local-cf.title'),
				badge: t('setup.presets.local-cf.badge'),
				description: t('setup.presets.local-cf.description'),
				components: ['base', 'nginx', 'php', 'composer', 'ssl', 'cloudflare']
			},
			{
				id: 'local-mobile',
				title: t('setup.presets.local-mobile.title'),
				badge: t('setup.presets.local-mobile.badge'),
				description: t('setup.presets.local-mobile.description'),
				components: ['base', 'java', 'node', 'android', 'flutter']
			}
		],
		edge: [
			{
				id: 'edge-client',
				title: t('setup.presets.edge-client.title'),
				badge: t('setup.presets.edge-client.badge'),
				recommended: true,
				description: t('setup.presets.edge-client.description'),
				components: ['base', 'netbird', 'nginx', 'php', 'composer', 'postgres', 'redis']
			},
			{
				id: 'edge-dev',
				title: t('setup.presets.edge-dev.title'),
				badge: t('setup.presets.edge-dev.badge'),
				description: t('setup.presets.edge-dev.description'),
				components: ['base', 'netbird', 'node', 'go', 'rust', 'nginx', 'php', 'composer', 'postgres', 'redis', 'zsh']
			},
			{
				id: 'edge-lite',
				title: t('setup.presets.edge-lite.title'),
				badge: t('setup.presets.edge-lite.badge'),
				description: t('setup.presets.edge-lite.description'),
				components: ['base', 'netbird', 'nginx', 'php', 'composer']
			},
			{
				id: 'edge-mobile',
				title: t('setup.presets.edge-mobile.title'),
				badge: t('setup.presets.edge-mobile.badge'),
				description: t('setup.presets.edge-mobile.description'),
				components: ['base', 'java', 'node', 'android', 'flutter']
			}
		],
		vps: [
			{
				id: 'vps-complete',
				title: t('setup.presets.vps-complete.title'),
				badge: t('setup.presets.vps-complete.badge'),
				recommended: true,
				description: t('setup.presets.vps-complete.description'),
				components: ['base', 'nginx', 'php', 'composer', 'postgres', 'redis', 'pdns', 'mail']
			},
			{
				id: 'vps-hosting',
				title: t('setup.presets.vps-hosting.title'),
				badge: t('setup.presets.vps-hosting.badge'),
				description: t('setup.presets.vps-hosting.description'),
				components: ['base', 'nginx', 'php', 'composer', 'postgres', 'redis']
			},
			{
				id: 'vps-dns-mail',
				title: t('setup.presets.vps-dns-mail.title'),
				badge: t('setup.presets.vps-dns-mail.badge'),
				description: t('setup.presets.vps-dns-mail.description'),
				components: ['base', 'pdns', 'mail']
			},
			{
				id: 'vps-web-lite',
				title: t('setup.presets.vps-web-lite.title'),
				badge: t('setup.presets.vps-web-lite.badge'),
				description: t('setup.presets.vps-web-lite.description'),
				components: ['base', 'nginx', 'php', 'composer']
			}
		]
	});

	const winDevSupported = new Set([
		'git',
		'node',
		'go',
		'rust',
		'python',
		'java',
		'nginx',
		'php',
		'composer',
		'ssl',
		'postgres',
		'redis',
		'android',
		'flutter',
		'cloudflare'
	]);

	let activeTab = $state<SetupTab>('presets');
	let componentStatuses = $state<Record<string, SetupComponentStatus>>({});
	let statusLoading = $state(true);
	let showAllComponents = $state(false);
	let modularSearch = $state('');
	let modularStatusFilter = $state<ModularStatusFilter>('all');
	let collapsedCategories = $state<Record<string, boolean>>({});
	let expandedPresetChips = $state<Record<string, boolean>>({});
	let fullStepsOpen = $state(false);
	let hasUserPickedOrca = $state(false);

	let selectedComponents = $state<Record<string, boolean>>({});
	let selectedVersions = $state<Record<string, string>>({
		node: '22',
		python: '3.14',
		java: '21',
		'android-avd': '35;google_apis_playstore',
		postgres: '18',
		php: '8.4',
		zsh: 'powerlevel10k',
		orca: 'desktop'
	});

	let tasks = $state<TaskRecord[]>([]);
	let taskPage = $state(1);
	let logDialogOpen = $state(false);
	let selectedTask = $state<TaskRecord | null>(null);

	const modularItemMap = $derived(
		new Map<string, ModularItem>(
			modularCategories.flatMap((cat) => cat.items.map((item) => [item.component, item]))
		)
	);

	const installPresets = $derived<InstallPreset[]>(
		(presetsByMode[activeMode] ?? presetsByMode.local).map((p) =>
			cp.isWinDev
				? {
						...p,
						components: p.components
							.map((c) => (c === 'base' ? 'git' : c))
							.filter((c) => winDevSupported.has(c))
					}
				: p
		)
	);

	const hiddenCount = $derived.by(() => {
		let count = 0;
		for (const cat of modularCategories) {
			for (const item of cat.items) {
				if (item.winDevOnly && !cp.isWinDev) {
					continue;
				}
				if (cp.isWinDev && !winDevSupported.has(item.component)) {
					continue;
				}
				if (item.modes && !item.modes.includes(activeMode)) {
					count++;
				}
			}
		}
		return count;
	});

	const visibleCategories = $derived.by(() =>
		modularCategories
			.map((cat) => ({
				...cat,
				items: cat.items.filter(
					(item) =>
						(!item.winDevOnly || cp.isWinDev) &&
						(!cp.isWinDev || winDevSupported.has(item.component)) &&
						(showAllComponents || !item.modes || item.modes.includes(activeMode))
				)
			}))
			.filter((cat) => cat.items.length > 0)
	);

	const visibleItemsFlat = $derived(visibleCategories.flatMap((cat) => cat.items));

	const visibleComponentSet = $derived(
		new Set(visibleItemsFlat.map((item) => item.component))
	);

	const installedCountTotal = $derived(
		visibleItemsFlat.filter((item) => isInstalled(item.component)).length
	);

	const missingCountTotal = $derived(visibleItemsFlat.length - installedCountTotal);

	const statusFilterOptions = $derived<{ value: ModularStatusFilter; label: string; count: number }[]>([
		{ value: 'all', label: t('setup.modularStatusAll'), count: visibleItemsFlat.length },
		{ value: 'missing', label: t('setup.modularStatusMissing'), count: missingCountTotal },
		{ value: 'installed', label: t('setup.modularStatusInstalled'), count: installedCountTotal }
	]);

	const filteredCategories = $derived.by(() => {
		const query = modularSearch.trim().toLowerCase();
		return visibleCategories
			.map((cat) => ({
				...cat,
				items: cat.items.filter((item) => {
					const installed = isInstalled(item.component);
					if (modularStatusFilter === 'installed' && !installed) return false;
					if (modularStatusFilter === 'missing' && installed) return false;
					if (!query) return true;
					return (
						item.label.toLowerCase().includes(query) ||
						item.component.toLowerCase().includes(query) ||
						item.description.toLowerCase().includes(query)
					);
				})
			}))
			.filter((cat) => cat.items.length > 0);
	});

	const filteredItemsCount = $derived(
		filteredCategories.reduce((sum, cat) => sum + cat.items.length, 0)
	);

	const selectedList = $derived.by(() => {
		const ordered: string[] = [];
		for (const cat of modularCategories) {
			for (const item of cat.items) {
				if (selectedComponents[item.component] && visibleComponentSet.has(item.component)) {
					ordered.push(item.component);
				}
			}
		}
		return ordered;
	});

	const installedInSelection = $derived(selectedList.filter((comp) => isInstalled(comp)));
	const missingInSelection = $derived(selectedList.filter((comp) => !isInstalled(comp)));

	const matchedPreset = $derived.by(() => {
		if (selectedList.length === 0) return undefined;
		return installPresets.find(
			(preset) =>
				preset.components.length === selectedList.length &&
				preset.components.every((comp) => Boolean(selectedComponents[comp]))
		);
	});

	const fullStepsInstalledCount = $derived(
		fullSetupSteps.filter((step) => isInstalled(step.component)).length
	);

	const paginatedTasks = $derived(
		tasks.slice((taskPage - 1) * TASK_PAGE_SIZE, taskPage * TASK_PAGE_SIZE)
	);

	function getComponentStatus(component: string): ResolvedStatus {
		if (component === 'orca') {
			const desktop = componentStatuses['orca-desktop'];
			if (desktop?.installed) {
				return { installed: true, version: desktop.version ?? '', variant: 'desktop' };
			}
			const headless = componentStatuses['orca-headless'];
			if (headless?.installed) {
				return { installed: true, version: headless.version ?? '', variant: 'headless' };
			}
			return { installed: false, version: '' };
		}
		const st = componentStatuses[component];
		return { installed: Boolean(st?.installed), version: st?.version ?? '' };
	}

	function isInstalled(component: string): boolean {
		return getComponentStatus(component).installed;
	}

	function formatVersionOption(item: ModularItem, value: string): string {
		if (item.component === 'orca') {
			return value === 'desktop' ? t('setup.variants.orcaDesktop') : t('setup.variants.orcaHeadless');
		}
		return value;
	}

	function formatInstalledBadge(item: ModularItem, status: ResolvedStatus): string {
		if (item.component === 'orca') {
			const variantLabel =
				status.variant === 'desktop'
					? t('setup.variants.orcaDesktop')
					: t('setup.variants.orcaHeadless');
			return status.version
				? t('setup.installedVariantVer', { variant: variantLabel, ver: status.version })
				: t('setup.installedVariantOnly', { variant: variantLabel });
		}
		return status.version
			? t('setup.installedBadgeVer', { ver: status.version })
			: t('common.status.installed');
	}

	function syncVersionsFromStatuses(statuses: Record<string, SetupComponentStatus>) {
		const next = { ...selectedVersions };

		const phpVer = statuses.php?.version;
		if (phpVer && ['8.4', '8.3', '8.2', '8.1'].includes(phpVer)) {
			next.php = phpVer;
		}

		const pgVer = statuses.postgres?.version;
		if (pgVer && ['18', '17', '16'].includes(pgVer)) {
			next.postgres = pgVer;
		}

		const nodeVer = statuses.node?.version?.replace(/^v/, '').split('.')[0];
		if (nodeVer && ['24', '22', '20'].includes(nodeVer)) {
			next.node = nodeVer;
		}

		const pyRaw = statuses.python?.version?.trim();
		const pyVer = pyRaw?.split('.').slice(0, 2).join('.');
		if (pyVer && ['3.15', '3.14', '3.13', '3.12', '3.11'].includes(pyVer)) {
			next.python = pyVer;
		}

		const javaRaw = statuses.java?.version?.trim();
		const javaVer = javaRaw?.startsWith('1.') ? javaRaw.split('.')[1] : javaRaw?.split('.')[0];
		if (javaVer && ['25', '21', '17'].includes(javaVer)) {
			next.java = javaVer;
		}

		const zshVer = statuses.zsh?.version;
		if (zshVer && ['powerlevel10k', 'agnoster', 'robbyrussell'].includes(zshVer)) {
			next.zsh = zshVer;
		}

		if (statuses['orca-desktop']?.installed) {
			next.orca = 'desktop';
		} else if (statuses['orca-headless']?.installed) {
			next.orca = 'headless';
		} else if (!hasUserPickedOrca) {
			next.orca = activeMode === 'local' ? 'desktop' : 'headless';
		}

		selectedVersions = next;
	}

	$effect(() => {
		const fallbackOrca = activeMode === 'local' ? 'desktop' : 'headless';
		if (!hasUserPickedOrca && !isInstalled('orca') && selectedVersions.orca !== fallbackOrca) {
			selectedVersions = { ...selectedVersions, orca: fallbackOrca };
		}
	});

	$effect(() => {
		const maxPage = Math.max(1, Math.ceil(tasks.length / TASK_PAGE_SIZE));
		if (taskPage > maxPage) {
			taskPage = maxPage;
		}
	});

	function formatComponentChip(component: string): string {
		const item = modularItemMap.get(component);
		if (!item) return component;
		if (item.versions && item.versions.length > 0) {
			const ver = selectedVersions[component] ?? item.defaultVersion;
			if (!ver) return item.label;
			return `${item.label} (${formatVersionOption(item, ver)})`;
		}
		return item.label;
	}

	function resolvePayloadItem(component: string): { component: string; version?: string } {
		if (component === 'orca') {
			const variant = selectedVersions.orca ?? (activeMode === 'local' ? 'desktop' : 'headless');
			return { component: variant === 'desktop' ? 'orca-desktop' : 'orca-headless' };
		}
		const item = modularItemMap.get(component);
		const ver = item?.versions?.length
			? (selectedVersions[component] ?? item.defaultVersion)
			: undefined;
		return ver ? { component, version: ver } : { component };
	}

	function buildPayloadItems(components: string[]): { component: string; version?: string }[] {
		return components.map(resolvePayloadItem);
	}

	function toggleComponent(component: string) {
		selectedComponents[component] = !selectedComponents[component];
	}

	function selectMissingVisible() {
		const next: Record<string, boolean> = {};
		for (const item of visibleItemsFlat) {
			if (!isInstalled(item.component)) {
				next[item.component] = true;
			}
		}
		selectedComponents = next;
	}

	function clearSelection() {
		selectedComponents = {};
	}

	function applyPresetToModular(preset: InstallPreset) {
		const next: Record<string, boolean> = {};
		for (const comp of preset.components) {
			next[comp] = true;
		}
		selectedComponents = next;
		modularSearch = '';
		modularStatusFilter = 'all';
		collapsedCategories = {};
		activeTab = 'modular';
	}

	function installPresetDirect(preset: InstallPreset) {
		const missing = preset.components.filter((comp) => !isInstalled(comp));
		const targets = missing.length > 0 ? missing : preset.components;
		const title =
			missing.length > 0 && missing.length < preset.components.length
				? t('setup.completingPresetLabel', { title: preset.title })
				: t('setup.presetTaskLabel', { title: preset.title });
		cp.triggerBatchInstall(title, buildPayloadItems(targets));
	}

	function installSingleModular(item: ModularItem) {
		const payload = resolvePayloadItem(item.component);
		if (item.component === 'mail') {
			cp.triggerBatchInstall(item.label, [payload]);
			return;
		}
		cp.triggerInstall(payload.component, payload.version);
	}

	function installModularList(components: string[], labelPrefix?: string) {
		if (components.length === 0) return;
		const label = labelPrefix
			? labelPrefix
			: matchedPreset
				? t('setup.presetTaskLabel', { title: matchedPreset.title })
				: t('setup.modularTaskTitle', { count: components.length });
		cp.triggerBatchInstall(label, buildPayloadItems(components));
	}

	async function loadComponentStatuses() {
		statusLoading = true;
		try {
			const res = await api.getSetupComponents();
			componentStatuses = res ?? {};
			syncVersionsFromStatuses(componentStatuses);
		} catch {
			// Keep modular installer usable if detection fails
		} finally {
			statusLoading = false;
		}
	}

	async function loadTaskHistory() {
		try {
			const res = await api.getTasks(30);
			tasks = res.tasks ?? [];
		} catch {
			tasks = [];
		}
	}

	async function refreshAll() {
		await Promise.all([loadComponentStatuses(), loadTaskHistory()]);
	}

	onMount(() => {
		void refreshAll();
	});

	$effect(() => {
		if (cp.refreshTick > 0) {
			void refreshAll();
		}
	});

	function openTaskLog(task: TaskRecord) {
		selectedTask = task;
		logDialogOpen = true;
	}

	function setCategoryOpen(id: CategoryId, open: boolean) {
		collapsedCategories = {
			...collapsedCategories,
			[id]: !open
		};
	}

	function togglePresetChips(presetId: string) {
		expandedPresetChips = {
			...expandedPresetChips,
			[presetId]: !expandedPresetChips[presetId]
		};
	}

	function resetModularFilters() {
		modularSearch = '';
		modularStatusFilter = 'all';
	}
</script>

<div class="flex flex-col gap-5 sm:gap-6">
	<!-- Page Header -->
	<div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
		<div class="min-w-0">
			<div class="flex flex-wrap items-center gap-2">
				<h1 class="text-xl font-bold tracking-tight sm:text-2xl">
					{t('setup.title')}
				</h1>
				{#if !cp.isWinDev}
					<Badge variant="outline" class="font-medium">
						{t('setup.modeBadgePrefix')} {MODE_LABELS[activeMode]}
					</Badge>
				{/if}
				<Badge variant="secondary" class="tabular-nums">
					{#if statusLoading}
						{t('setup.scanningBadge')}
					{:else}
						{t('setup.installedSummaryBadge', { installed: installedCountTotal, total: visibleComponentSet.size })}
					{/if}
				</Badge>
			</div>
			<p class="mt-0.5 text-sm text-muted-foreground">
				{#if cp.isWinDev}
					{t('setup.subtitleWinDev')}
				{:else if activeMode === 'vps'}
					{t('setup.subtitleVps')}
				{:else if activeMode === 'edge'}
					{t('setup.subtitleEdge')}
				{:else}
					{t('setup.subtitleLocal')}
				{/if}
			</p>
		</div>
		<div class="flex flex-wrap items-center gap-2 shrink-0">
			{#if !cp.isWinDev}
				<Button variant="outline" size="sm" onclick={() => modeStore.openModal()}>
					{t('setup.switchModeBtn')}
				</Button>
			{/if}
			<Button variant="outline" size="sm" disabled={statusLoading} onclick={refreshAll}>
				{#if statusLoading}
					<Spinner data-icon="inline-start" />
					{t('setup.checkingBtn')}
				{:else}
					<RefreshCwIcon data-icon="inline-start" />
					{t('setup.checkInstalledBtn')}
				{/if}
			</Button>
		</div>
	</div>

	<!-- Main Tabbed Workspace -->
	<Card.Root class="gap-0 py-0">
		<Tabs.Root bind:value={activeTab} class="gap-0">
			<div class="flex flex-col border-b">
				<div class="px-4 pt-3.5 pb-1.5">
					<h2 class="text-base font-semibold tracking-tight">
						{t('setup.cardTitle', { mode: cp.isWinDev ? 'Windows Dev' : MODE_LABELS[activeMode] })}
					</h2>
					<p class="text-xs text-muted-foreground">
						{t('setup.cardDesc')}
					</p>
				</div>

				<div class="px-4">
					<Tabs.List
						variant="line"
						aria-label={t('setup.tabs.ariaLabel')}
						class="h-11 group-data-horizontal/tabs:h-11 w-full flex-nowrap items-stretch justify-start gap-1.5 overflow-x-auto overflow-y-hidden rounded-none bg-transparent p-0 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden sm:gap-2"
					>
						<Tabs.Trigger value="presets" class={TAB_TRIGGER_CLASS}>
							<SparklesIcon aria-hidden="true" class="size-3.5" />
							<span>{t('setup.tabs.presets')}</span>
							<span class="rounded-full bg-muted px-1.5 py-0.5 text-[11px] leading-none font-medium tabular-nums text-muted-foreground">
								{installPresets.length}
							</span>
						</Tabs.Trigger>

						<Tabs.Trigger value="modular" class={TAB_TRIGGER_CLASS}>
							<PackageIcon aria-hidden="true" class="size-3.5" />
							<span>{t('setup.tabs.modular')}</span>
							<span class="rounded-full bg-muted px-1.5 py-0.5 text-[11px] leading-none font-medium tabular-nums text-muted-foreground">
								{visibleComponentSet.size}
							</span>
							{#if selectedList.length > 0}
								<span class="rounded-full bg-primary/15 px-1.5 py-0.5 text-[11px] leading-none font-semibold tabular-nums text-primary">
									{selectedList.length}
								</span>
							{/if}
						</Tabs.Trigger>

						<Tabs.Trigger value="history" class={TAB_TRIGGER_CLASS}>
							<HistoryIcon aria-hidden="true" class="size-3.5" />
							<span>{t('setup.tabs.history')}</span>
							<span class="rounded-full bg-muted px-1.5 py-0.5 text-[11px] leading-none font-medium tabular-nums text-muted-foreground">
								{tasks.length}
							</span>
						</Tabs.Trigger>
					</Tabs.List>
				</div>
			</div>

			<!-- Tab 1: Quick Presets + Collapsible Full Auto Setup -->
			<Tabs.Content value="presets" class="mt-0 flex flex-col gap-5 p-4">
				<section aria-labelledby="preset-heading" class="flex flex-col gap-3">
					<div>
						<h3 id="preset-heading" class="text-sm font-semibold text-foreground">
							{t('setup.presetHeading', { mode: cp.isWinDev ? 'Windows Dev' : MODE_LABELS[activeMode] })}
						</h3>
						<p class="text-xs text-muted-foreground">
							{t('setup.presetSubheading')}
						</p>
					</div>

					<div class="grid grid-cols-1 gap-3 md:grid-cols-2">
						{#each installPresets as preset (preset.id)}
							{@const isActivePreset = matchedPreset?.id === preset.id}
							{@const installedInPreset = preset.components.filter((c) => isInstalled(c)).length}
							{@const missingInPreset = preset.components.filter((c) => !isInstalled(c))}
							{@const allPresetInstalled = missingInPreset.length === 0}
							{@const isExpanded = Boolean(expandedPresetChips[preset.id])}
							{@const displayedChips = isExpanded
								? preset.components
								: preset.components.slice(0, MAX_PRESET_CHIPS)}
							{@const hiddenChipCount = preset.components.length - MAX_PRESET_CHIPS}
							<div
								class="flex flex-col justify-between gap-3 rounded-xl border p-4 transition-colors {isActivePreset
									? 'border-primary/70 bg-primary/[0.03]'
									: preset.recommended
										? 'border-primary/35 bg-card'
										: 'border-border bg-card'}"
							>
								<div class="flex flex-col gap-2">
									<div class="flex items-start justify-between gap-2">
										<h4 class="text-sm font-semibold leading-snug text-foreground">
											{preset.title}
										</h4>
										<div class="flex shrink-0 flex-wrap items-center gap-1.5">
											<span
												class="rounded-md border px-2 py-0.5 text-[11px] font-medium tabular-nums {allPresetInstalled
													? 'border-success/40 bg-success/10 text-success'
													: 'border-border bg-muted text-muted-foreground'}"
											>
												{allPresetInstalled
													? t('setup.presetCompleteBadge')
													: t('setup.presetInstalledRatio', {
															installed: installedInPreset,
															total: preset.components.length
														})}
											</span>
											<span
												class="rounded-md border px-2 py-0.5 text-[11px] font-medium {preset.recommended
													? 'border-primary/40 bg-primary/10 text-primary'
													: 'border-border bg-muted text-muted-foreground'}"
											>
												{isActivePreset ? t('setup.presetActiveInModular') : preset.badge}
											</span>
										</div>
									</div>

									<p class="text-xs leading-relaxed text-muted-foreground">
										{preset.description}
									</p>

									<div class="mt-0.5 flex flex-wrap items-center gap-1.5">
										{#each displayedChips as comp (comp)}
											{@const done = isInstalled(comp)}
											<span
												class="inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[11px] {done
													? 'border-success/40 bg-success/10 text-success'
													: 'border-border/70 bg-background text-foreground/85'}"
											>
												{#if done}
													<CheckIcon class="size-3 shrink-0" />
												{/if}
												{formatComponentChip(comp)}
											</span>
										{/each}
										{#if hiddenChipCount > 0}
											<button
												type="button"
												onclick={() => togglePresetChips(preset.id)}
												class="inline-flex items-center rounded border border-dashed border-border px-1.5 py-0.5 text-[11px] font-medium text-muted-foreground transition-colors hover:border-foreground/40 hover:text-foreground"
											>
												{isExpanded
													? t('setup.presetLessChips')
													: t('setup.presetMoreChips', { count: hiddenChipCount })}
											</button>
										{/if}
									</div>
								</div>

								<div class="flex flex-wrap items-center gap-2 border-t border-border/60 pt-3">
									<Button
										type="button"
										size="sm"
										variant={allPresetInstalled ? 'outline' : 'default'}
										aria-label={t('setup.installPresetAria', { title: preset.title })}
										onclick={() => installPresetDirect(preset)}
									>
										{allPresetInstalled
											? t('setup.reinstallPresetBtn')
											: missingInPreset.length < preset.components.length
												? t('setup.installMissingPresetBtn', { count: missingInPreset.length })
												: t('setup.installPresetBtn')}
									</Button>
									<Button
										type="button"
										variant="outline"
										size="sm"
										aria-label={t('setup.selectModularAria', { title: preset.title })}
										onclick={() => applyPresetToModular(preset)}
									>
										{t('setup.selectInModularBtn')}
									</Button>
								</div>
							</div>
						{/each}
					</div>
				</section>

				{#if !cp.isWinDev}
					<Collapsible.Root bind:open={fullStepsOpen} class="rounded-xl border bg-muted/20">
						<div class="flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:justify-between">
							<div class="min-w-0 flex-1 space-y-1">
								<div class="flex flex-wrap items-center gap-2">
									<h3 class="text-sm font-semibold text-foreground">
										{t('setup.fullSetupTitle')}
									</h3>
									<Badge variant="outline" class="text-[11px] tabular-nums">
										{t('setup.fullSetupProgressBadge', { installed: fullStepsInstalledCount })}
									</Badge>
									{#if activeMode !== 'local'}
										<Badge variant="secondary" class="text-[11px]">{t('setup.fullSetupBadge')}</Badge>
									{/if}
								</div>
								<p class="text-xs leading-relaxed text-muted-foreground">
									{#if activeMode === 'vps'}
										{t('setup.fullSetupDescVps')}
									{:else if activeMode === 'edge'}
										{t('setup.fullSetupDescEdge')}
									{:else}
										{t('setup.fullSetupDescDefault')}
									{/if}
								</p>
							</div>

							<div class="flex flex-wrap items-center gap-2 shrink-0">
								<Collapsible.Trigger
									class="inline-flex h-8 items-center gap-1.5 rounded-md border border-border bg-background px-2.5 text-xs font-medium text-foreground transition-colors hover:bg-muted"
								>
									<ChevronDownIcon
										class="size-3.5 transition-transform duration-150 {fullStepsOpen ? 'rotate-180' : ''}"
									/>
									{fullStepsOpen ? t('setup.fullSetupToggleHide') : t('setup.fullSetupToggleShow')}
								</Collapsible.Trigger>
								<Button
									size="sm"
									variant={activeMode === 'local' ? 'default' : 'outline'}
									onclick={() => cp.triggerInstall('full-install')}
								>
									<ZapIcon data-icon="inline-start" />
									{t('setup.runFullSetupBtn')}
								</Button>
							</div>
						</div>

						<Collapsible.Content class="border-t border-border/60 bg-background/60 px-4 py-3.5">
							<div class="grid gap-2 text-xs sm:grid-cols-2 lg:grid-cols-3">
								{#each fullSetupSteps as step (step.component)}
									{@const stepInstalled = isInstalled(step.component)}
									<div class="flex items-center gap-2 {stepInstalled ? 'text-foreground' : 'text-muted-foreground'}">
										{#if stepInstalled}
											<CheckIcon class="size-3.5 shrink-0 text-success" />
										{:else}
											<CircleIcon class="size-3 shrink-0 text-muted-foreground/45" />
										{/if}
										<span class="truncate">{step.label}</span>
									</div>
								{/each}
							</div>
						</Collapsible.Content>
					</Collapsible.Root>
				{/if}
			</Tabs.Content>

			<!-- Tab 2: Compact Modular Component List -->
			<Tabs.Content value="modular" class="mt-0 flex flex-col">
				<!-- Search, Status Filter & Quick Selection Bar -->
				<div class="flex flex-col gap-3 border-b bg-muted/20 px-4 py-3">
					<div class="flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between">
						<div class="flex flex-1 flex-col gap-2 sm:flex-row sm:items-center">
							<search class="w-full sm:max-w-xs">
								<InputGroup.Root class="h-8 bg-background">
									<InputGroup.Addon align="inline-start">
										<SearchIcon />
									</InputGroup.Addon>
									<InputGroup.Input
										type="search"
										placeholder={t('setup.modularSearchPlaceholder')}
										aria-label={t('setup.modularSearchAria')}
										bind:value={modularSearch}
									/>
									{#if modularSearch}
										<InputGroup.Button
											size="icon-xs"
											aria-label={t('setup.modularClearSearch')}
											onclick={() => (modularSearch = '')}
										>
											<XIcon />
										</InputGroup.Button>
									{/if}
								</InputGroup.Root>
							</search>

							<div class="inline-flex w-fit items-center rounded-lg border bg-background p-0.5 text-xs">
								{#each statusFilterOptions as opt (opt.value)}
									<button
										type="button"
										onclick={() => (modularStatusFilter = opt.value)}
										class="rounded-md px-2.5 py-1 font-medium transition-colors {modularStatusFilter === opt.value
											? 'bg-primary text-primary-foreground'
											: 'text-muted-foreground hover:text-foreground'}"
									>
										{opt.label} ({opt.count})
									</button>
								{/each}
							</div>
						</div>

						<div class="flex flex-wrap items-center gap-2">
							{#if hiddenCount > 0}
								<Button
									type="button"
									variant="outline"
									size="sm"
									onclick={() => (showAllComponents = !showAllComponents)}
								>
									<LayersIcon data-icon="inline-start" />
									{showAllComponents
										? t('setup.filterModeBtn', { mode: MODE_LABELS[activeMode] })
										: t('setup.allComponentsBtn', { count: hiddenCount })}
								</Button>
							{/if}
							<Button
								type="button"
								variant="outline"
								size="sm"
								disabled={missingCountTotal === 0}
								onclick={selectMissingVisible}
							>
								{missingCountTotal > 0
									? t('setup.selectMissingBtn', { count: missingCountTotal })
									: t('setup.noMissingBtn')}
							</Button>
							{#if selectedList.length > 0}
								<Button type="button" variant="ghost" size="sm" onclick={clearSelection}>
									{t('common.actions.clear')}
								</Button>
							{/if}
						</div>
					</div>

					<div class="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
						<span>
							{#if selectedList.length === 0}
								{t('setup.modularEmptyHint')}
							{:else if matchedPreset}
								{t('setup.modularMatchedPreset', {
									total: selectedList.length,
									title: matchedPreset.title,
									installed: installedInSelection.length,
									missing: missingInSelection.length
								})}
							{:else}
								{t('setup.modularSelectedSummary', {
									total: selectedList.length,
									installed: installedInSelection.length,
									missing: missingInSelection.length
								})}
							{/if}
						</span>
						<span class="tabular-nums">
							{t('setup.modularCountShown', { shown: filteredItemsCount, total: visibleItemsFlat.length })}
						</span>
					</div>
				</div>

				<!-- Categorized Compact List -->
				<div class="flex flex-col gap-4 p-4">
					{#if filteredCategories.length === 0}
						<div class="flex flex-col items-center justify-center gap-2.5 rounded-xl border border-dashed py-10 text-center">
							<p class="text-sm text-muted-foreground">{t('setup.modularNoMatch')}</p>
							<Button variant="outline" size="xs" onclick={resetModularFilters}>
								{t('setup.modularClearSearch')}
							</Button>
						</div>
					{:else}
						{#each filteredCategories as cat (cat.id)}
							{@const isCollapsed = Boolean(collapsedCategories[cat.id])}
							{@const catInstalled = cat.items.filter((i) => isInstalled(i.component)).length}
							<Collapsible.Root
								open={!isCollapsed}
								onOpenChange={(open) => setCategoryOpen(cat.id, open)}
								class="overflow-hidden rounded-xl border bg-card"
							>
								<Collapsible.Trigger
									class="flex w-full items-center justify-between gap-3 bg-muted/35 px-3.5 py-2.5 text-left transition-colors hover:bg-muted/55"
								>
									<div class="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
										<span class="text-xs font-bold uppercase tracking-wider text-foreground">
											{cat.title}
										</span>
										<span class="hidden text-xs text-muted-foreground sm:inline">
											— {cat.description}
										</span>
									</div>
									<div class="flex shrink-0 items-center gap-2">
										<Badge variant="secondary" class="text-[11px] tabular-nums">
											{catInstalled}/{cat.items.length}
										</Badge>
										<ChevronDownIcon
											class="size-4 text-muted-foreground transition-transform duration-150 {isCollapsed ? '-rotate-90' : ''}"
										/>
									</div>
								</Collapsible.Trigger>

								<Collapsible.Content>
									<div class="divide-y divide-border/70 border-t border-border/70">
										{#each cat.items as item (item.component)}
											{@const isChecked = Boolean(selectedComponents[item.component])}
											{@const status = getComponentStatus(item.component)}
											{@const installed = status.installed}
											{@const inputId = `modular-item-${item.component}`}
											{@const currentVer = selectedVersions[item.component] ?? item.defaultVersion ?? ''}
											<div
												class="flex flex-col gap-2.5 px-3.5 py-3 transition-colors sm:flex-row sm:items-center sm:justify-between {isChecked
													? 'bg-primary/[0.04]'
													: 'hover:bg-muted/20'}"
											>
												<label
													for={inputId}
													class="flex min-w-0 flex-1 cursor-pointer items-start gap-3 select-none sm:items-center"
												>
													<input
														id={inputId}
														type="checkbox"
														checked={isChecked}
														onchange={() => toggleComponent(item.component)}
														class="mt-0.5 size-4 shrink-0 cursor-pointer rounded border-input accent-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring sm:mt-0"
													/>
													<div class="min-w-0 flex-1">
														<div class="flex flex-wrap items-center gap-2">
															<span class="text-sm font-medium text-foreground">
																{item.label}
															</span>
															{#if installed}
																<StatusBadge
																	tone="success"
																	label={formatInstalledBadge(item, status)}
																/>
															{/if}
														</div>
														<p class="mt-0.5 text-xs text-muted-foreground line-clamp-1">
															{item.description}
														</p>
													</div>
												</label>

												<div class="flex flex-wrap items-center justify-end gap-1.5 pl-7 sm:shrink-0 sm:pl-0">
													{#if item.component === 'docker'}
														<Button
															type="button"
															variant="ghost"
															size="sm"
															aria-label={t('setup.dockerConfigAria')}
															onclick={() => cp.openServiceConfig('docker')}
														>
															<SettingsIcon data-icon="inline-start" />
															{t('common.actions.configure')}
														</Button>
													{/if}
													{#if item.component === 'rust' && installed}
														<Button
															type="button"
															variant="ghost"
															size="sm"
															aria-label={t('setup.sccacheStatsAria')}
															onclick={() => cp.openSccacheStats()}
														>
															<ActivityIcon data-icon="inline-start" />
															{t('setup.sccacheStatsBtn')}
														</Button>
													{/if}

													{#if item.versions && item.versions.length > 0}
														<Select.Root
															type="single"
															value={currentVer}
															onValueChange={(v) => {
																if (!v) return;
																if (item.component === 'orca') {
																	hasUserPickedOrca = true;
																}
																selectedVersions = { ...selectedVersions, [item.component]: v };
															}}
														>
															<Select.Trigger
																size="sm"
																class="min-w-28 text-xs"
																aria-label={t('setup.versionAria', { label: item.label })}
															>
																{item.isVariantSelector
																	? t('setup.variantPrefix', { ver: formatVersionOption(item, currentVer) })
																	: t('setup.versionPrefix', { ver: currentVer })}
															</Select.Trigger>
															<Select.Content>
																<Select.Group>
																	{#each item.versions as v (v)}
																		<Select.Item value={v}>{formatVersionOption(item, v)}</Select.Item>
																	{/each}
																</Select.Group>
															</Select.Content>
														</Select.Root>
													{:else}
														<span class="hidden px-1.5 text-[11px] text-muted-foreground/75 md:inline">
															{t('setup.autoLatest')}
														</span>
													{/if}

													<Button
														type="button"
														variant={installed ? 'outline' : 'secondary'}
														size="sm"
														aria-label={t('setup.installOnlyAria', {
															action: installed ? t('setup.reinstallVerb') : t('setup.installVerb'),
															label: item.label
														})}
														onclick={() => installSingleModular(item)}
													>
														{installed ? t('setup.reinstallOnlyBtn') : t('setup.installOnlyBtn')}
													</Button>
												</div>
											</div>
										{/each}
									</div>
								</Collapsible.Content>
							</Collapsible.Root>
						{/each}
					{/if}

					<!-- Single Sticky Batch Action Bar -->
					{#if selectedList.length > 0}
						<div class="sticky bottom-3 z-10 flex flex-col gap-3 rounded-xl border border-primary/35 bg-card/95 p-3.5 shadow-md backdrop-blur-sm sm:flex-row sm:items-center sm:justify-between">
							<div class="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
								<span class="mr-1 text-xs font-semibold text-foreground">
									{t('setup.selectedCountLabel', { count: selectedList.length })}
								</span>
								{#each selectedList as comp (comp)}
									{@const done = isInstalled(comp)}
									<span
										class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-xs {done
											? 'border-success/40 bg-success/10 text-success'
											: 'border-border bg-background text-foreground'}"
									>
										{#if done}
											<CheckIcon class="size-3 shrink-0" />
										{/if}
										{formatComponentChip(comp)}
									</span>
								{/each}
							</div>
							<div class="flex flex-wrap items-center gap-2 shrink-0">
								<Button type="button" variant="ghost" size="sm" onclick={clearSelection}>
									{t('common.actions.clear')}
								</Button>
								{#if missingInSelection.length > 0}
									<Button
										type="button"
										size="sm"
										onclick={() =>
											installModularList(
												missingInSelection,
												t('setup.installNewBtn', { count: missingInSelection.length })
											)}
									>
										{t('setup.installNewBtn', { count: missingInSelection.length })}
									</Button>
									{#if installedInSelection.length > 0}
										<Button
											type="button"
											variant="outline"
											size="sm"
											onclick={() => installModularList(selectedList)}
										>
											{t('setup.reinstallAllBtn', { count: selectedList.length })}
										</Button>
									{/if}
								{:else}
									<Button
										type="button"
										variant="outline"
										size="sm"
										onclick={() =>
											installModularList(
												selectedList,
												t('setup.updateReinstallTask', { count: selectedList.length })
											)}
									>
										{t('setup.updateReinstallBtn', { count: selectedList.length })}
									</Button>
								{/if}
							</div>
						</div>
					{/if}
				</div>
			</Tabs.Content>

			<!-- Tab 3: Runner Task History -->
			<Tabs.Content value="history" class="mt-0 flex flex-col">
				<div class="flex flex-col gap-2.5 border-b bg-muted/20 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
					<div>
						<h3 class="text-sm font-semibold text-foreground">{t('setup.historyTitle')}</h3>
						<p class="text-xs text-muted-foreground">{t('setup.historyDesc')}</p>
					</div>
					<div class="flex flex-wrap items-center gap-2">
						<Button variant="outline" size="sm" onclick={() => cp.openTerminal()}>
							<TerminalIcon data-icon="inline-start" />
							{t('setup.openTerminalBtn')}
						</Button>
						<Button variant="outline" size="sm" onclick={loadTaskHistory}>
							<RefreshCwIcon data-icon="inline-start" />
							{t('common.actions.refresh')}
						</Button>
					</div>
				</div>

				<div class="p-3 sm:p-0">
					<ResponsiveTableWrapper label={t('setup.historyTableAria')} class="rounded-none border-0 bg-transparent">
						<Table.Root class="sm:[&_th:first-child]:pl-4 sm:[&_td:first-child]:pl-4 sm:[&_th:last-child]:pr-4 sm:[&_td:last-child]:pr-4">
							<Table.Header>
								<Table.Row>
									<Table.Head>{t('setup.taskCol')}</Table.Head>
									<Table.Head>{t('setup.statusCol')}</Table.Head>
									<Table.Head>{t('setup.startedAtCol')}</Table.Head>
									<Table.Head class="text-right">{t('setup.logCol')}</Table.Head>
								</Table.Row>
							</Table.Header>
							<Table.Body>
								{#if tasks.length === 0}
									<Table.Row>
										<Table.Cell colspan={4} class="py-8 text-center text-muted-foreground">
											{t('setup.noHistory')}
										</Table.Cell>
									</Table.Row>
								{:else}
									{#each paginatedTasks as task (task.id)}
										<Table.Row>
											<Table.Cell data-label={t('setup.taskCol')} class="font-medium">{task.command}</Table.Cell>
											<Table.Cell data-label={t('setup.statusCol')}>
												<StatusBadge
													tone={task.status === 'success'
														? 'success'
														: task.status === 'failed'
															? 'destructive'
															: 'info'}
													label={task.status}
												/>
											</Table.Cell>
											<Table.Cell data-label={t('setup.startedAtCol')} class="font-mono text-xs text-muted-foreground">
												{i18n.formatDateTime(task.started_at)}
											</Table.Cell>
											<Table.Cell data-label={t('setup.logCol')} class="text-right">
												<Button variant="outline" size="xs" onclick={() => openTaskLog(task)}>
													<FileTextIcon data-icon="inline-start" />
													{t('setup.viewLogBtn')}
												</Button>
											</Table.Cell>
										</Table.Row>
									{/each}
								{/if}
							</Table.Body>
						</Table.Root>
					</ResponsiveTableWrapper>
					<PaginationBar
						bind:page={taskPage}
						totalItems={tasks.length}
						pageSize={TASK_PAGE_SIZE}
						itemLabel={t('setup.historyItemLabel')}
						class="mt-3 rounded-lg border bg-card sm:mt-0 sm:rounded-none sm:border-0 sm:border-t"
					/>
				</div>
			</Tabs.Content>
		</Tabs.Root>
	</Card.Root>
</div>

<Dialog.Root bind:open={logDialogOpen}>
	<Dialog.Content class="flex max-h-[85dvh] flex-col gap-3 sm:max-w-3xl">
		<Dialog.Header>
			<Dialog.Title>{selectedTask?.command || t('setup.logDialogDefaultTitle')}</Dialog.Title>
			{#if selectedTask}
				<Dialog.Description class="font-mono text-xs">
					{t('setup.logDialogStatus', {
						status: selectedTask.status,
						time: i18n.formatDateTime(selectedTask.started_at)
					})}
				</Dialog.Description>
			{/if}
		</Dialog.Header>
		<pre
			class="max-h-[55dvh] overflow-auto rounded-lg border bg-terminal p-4 font-mono text-xs leading-relaxed text-terminal-foreground whitespace-pre-wrap break-words"
		>{selectedTask?.log_output || t('setup.logDialogEmpty')}</pre>
		<Dialog.Footer>
			<Button type="button" onclick={() => (logDialogOpen = false)}>{t('common.actions.close')}</Button>
		</Dialog.Footer>
	</Dialog.Content>
</Dialog.Root>
