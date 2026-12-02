<script lang="ts">
	import { api, ApiError } from '#lib/api/client.js';
	import { i18n, t } from '#lib/i18n/index.svelte.js';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import * as Dialog from '#lib/components/ui/dialog/index.js';
	import { Field, FieldDescription, FieldLabel } from '#lib/components/ui/field/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import * as NativeSelect from '#lib/components/ui/native-select/index.js';
	import { Spinner } from '#lib/components/ui/spinner/index.js';
	import { cp } from '#lib/stores/control-plane.svelte.js';
	import type { CFHostCheckResult, CFZoneInfo, OrcaDomainStatus } from '#lib/types/api.js';
	import AlertCircleIcon from '@lucide/svelte/icons/alert-circle';
	import CheckCircle2Icon from '@lucide/svelte/icons/check-circle-2';
	import CloudIcon from '@lucide/svelte/icons/cloud';
	import CopyIcon from '@lucide/svelte/icons/copy';
	import ExternalLinkIcon from '@lucide/svelte/icons/external-link';
	import GlobeIcon from '@lucide/svelte/icons/globe';
	import PlayIcon from '@lucide/svelte/icons/play';
	import QrCodeIcon from '@lucide/svelte/icons/qr-code';
	import ShieldCheckIcon from '@lucide/svelte/icons/shield-check';
	import Trash2Icon from '@lucide/svelte/icons/trash-2';
	import { onDestroy, untrack } from 'svelte';
	import { toast } from 'svelte-sonner';

	let {
		open = $bindable(false),
		onChanged,
		onOpenPairing
	}: {
		open: boolean;
		onChanged?: () => void;
		onOpenPairing?: () => void;
	} = $props();

	let loading = $state(false);
	let busy = $state(false);
	let errorMsg = $state<string | null>(null);
	let status = $state<OrcaDomainStatus | null>(null);

	// Form state
	let domainInputMode = $state<'subdomain' | 'custom'>('subdomain');
	let rootZone = $state('');
	let cfZoneRoot = $state('');
	let subPrefix = $state('orca');
	let customDomain = $state('');
	let sslMode = $state<'cloudflare' | 'edge' | 'letsencrypt' | 'local' | 'external' | 'none'>('cloudflare');
	let sslEmail = $state('');
	let syncDNS = $state(true);
	let useForPairing = $state(true);

	// Cloudflare Tunnel state
	let selectedCFProfile = $state('');
	let cfZones = $state<CFZoneInfo[]>([]);
	let cfZonesLoading = $state(false);
	let cfZonesError = $state('');
	let cfStartingTunnel = $state(false);
	let startingOrca = $state(false);
	let switchingPairing = $state(false);
	let cfHostCheck = $state<CFHostCheckResult | null>(null);
	let cfHostChecking = $state(false);
	let cfHostCheckTimer: ReturnType<typeof setTimeout> | null = null;
	let cfHostCheckSeq = 0;

	const activeExistingDomain = $derived(status?.domain || status?.detected_proxy_domain || '');
	const cfProfiles = $derived(status?.cf_profiles ?? []);
	const cfReadyProfiles = $derived(cfProfiles.filter((p) => p.ready));
	const cfHasAPI = $derived(Boolean(status?.cf_has_api && cfReadyProfiles.length > 0));
	const selectedCFProfileInfo = $derived(cfProfiles.find((p) => p.name === selectedCFProfile) ?? null);
	const availableCFZoneNames = $derived(
		Array.from(new Set(cfZones.map((z) => z.name.trim().toLowerCase()).filter(Boolean)))
	);
	const activeRootDomains = $derived(
		sslMode === 'cloudflare' ? availableCFZoneNames : (status?.available_domains ?? [])
	);
	const activeRootZone = $derived(sslMode === 'cloudflare' ? cfZoneRoot : rootZone);

	const resolvedDomain = $derived.by(() => {
		if (domainInputMode === 'subdomain' && activeRootDomains.length > 0 && activeRootZone) {
			const cleanPrefix = subPrefix.trim().toLowerCase().replace(/\.+$/, '');
			return cleanPrefix ? `${cleanPrefix}.${activeRootZone}` : activeRootZone;
		}
		return customDomain.trim().toLowerCase().replace(/\.+$/, '');
	});

	const hasCFHostConflict = $derived.by(() => {
		if (sslMode !== 'cloudflare' || !cfHostCheck || cfHostCheck.available) return false;
		const detHost = status?.detected_cf_exposure?.public_host?.toLowerCase();
		if (detHost && detHost === resolvedDomain) return false;
		return true;
	});

	onDestroy(() => {
		if (cfHostCheckTimer) {
			clearTimeout(cfHostCheckTimer);
			cfHostCheckTimer = null;
		}
	});

	async function loadCFZones(profName: string) {
		if (!profName) {
			cfZones = [];
			cfZoneRoot = '';
			cfZonesError = '';
			return;
		}
		cfZonesLoading = true;
		cfZonesError = '';
		try {
			const res = await api.listCFProfileZones(profName);
			if (selectedCFProfile !== profName) return;
			cfZones = res.zones ?? [];
			const names = Array.from(new Set(cfZones.map((z) => z.name.trim().toLowerCase()).filter(Boolean)));
			if (names.length > 0) {
				if (!cfZoneRoot || !names.includes(cfZoneRoot)) {
					cfZoneRoot = names[0];
				}
				if (sslMode === 'cloudflare' && !customDomain) {
					domainInputMode = 'subdomain';
				}
			} else {
				cfZoneRoot = '';
				if (sslMode === 'cloudflare') {
					domainInputMode = 'custom';
				}
			}
		} catch (err) {
			if (selectedCFProfile !== profName) return;
			cfZones = [];
			cfZoneRoot = '';
			cfZonesError = err instanceof ApiError || err instanceof Error ? err.message : '';
			if (sslMode === 'cloudflare') {
				domainInputMode = 'custom';
			}
		} finally {
			if (selectedCFProfile === profName) {
				cfZonesLoading = false;
			}
		}
	}

	async function loadStatus() {
		loading = true;
		errorMsg = null;
		try {
			const res = await api.getOrcaDomain();
			status = res;

			const profs = res.cf_profiles ?? [];
			const readyProfs = profs.filter((p) => p.ready);
			if (readyProfs.length > 0) {
				if (!selectedCFProfile || !readyProfs.some((p) => p.name === selectedCFProfile)) {
					selectedCFProfile = readyProfs[0].name;
				}
			} else if (profs.length > 0) {
				if (!selectedCFProfile || !profs.some((p) => p.name === selectedCFProfile)) {
					selectedCFProfile = profs[0].name;
				}
			} else {
				selectedCFProfile = '';
			}

			if (res.available_domains.length > 0) {
				if (!rootZone || !res.available_domains.includes(rootZone)) {
					rootZone = res.available_domains[0];
				}
			}

			customDomain = res.domain || res.detected_proxy_domain || '';
			if (res.cf_has_api) {
				sslMode = 'cloudflare';
			} else if (res.server_mode === 'edge') {
				sslMode = res.edge_configured ? 'edge' : 'external';
			} else if (res.server_mode === 'vps') {
				sslMode = 'letsencrypt';
			} else if (profs.length > 0) {
				sslMode = 'external';
			} else {
				sslMode = 'local';
			}

			if (sslMode === 'cloudflare') {
				if (selectedCFProfile) {
					void loadCFZones(selectedCFProfile);
				}
			} else if (res.available_domains.length === 0) {
				domainInputMode = 'custom';
			} else {
				domainInputMode = 'subdomain';
			}
		} catch (err) {
			errorMsg =
				err instanceof ApiError || err instanceof Error ? err.message : t('modals.orcaDomain.loadErrorFallback');
		} finally {
			loading = false;
		}
	}

	$effect(() => {
		if (open) {
			untrack(() => {
				void loadStatus();
			});
		}
	});

	$effect(() => {
		if (open && cp.refreshTick > 0) {
			untrack(() => {
				void loadStatus();
			});
		}
	});

	$effect(() => {
		const isOpen = open;
		const existing = activeExistingDomain;
		const mode = sslMode;
		const profName = selectedCFProfileInfo?.has_api_token ? selectedCFProfileInfo.name : '';
		const host = resolvedDomain;

		if (cfHostCheckTimer) {
			clearTimeout(cfHostCheckTimer);
			cfHostCheckTimer = null;
		}
		if (!isOpen || existing || mode !== 'cloudflare' || !profName || !host || !host.includes('.')) {
			cfHostCheckSeq += 1;
			cfHostCheck = null;
			cfHostChecking = false;
			return;
		}

		const seq = ++cfHostCheckSeq;
		cfHostChecking = true;
		cfHostCheckTimer = setTimeout(async () => {
			try {
				const chk = await api.checkCFHost(profName, host, host);
				if (seq !== cfHostCheckSeq) return;
				cfHostCheck = chk;
			} catch {
				if (seq !== cfHostCheckSeq) return;
				cfHostCheck = null;
			} finally {
				if (seq === cfHostCheckSeq) {
					cfHostChecking = false;
				}
			}
		}, 350);
	});

	function handleCFProfileChange(nextProf: string) {
		selectedCFProfile = nextProf;
		cfZoneRoot = '';
		cfZones = [];
		void loadCFZones(nextProf);
	}

	function handleSSLModeChange(nextMode: typeof sslMode) {
		sslMode = nextMode;
		if (nextMode === 'cloudflare') {
			if (selectedCFProfile && cfZones.length === 0 && !cfZonesLoading) {
				void loadCFZones(selectedCFProfile);
			}
			if (availableCFZoneNames.length > 0) {
				domainInputMode = 'subdomain';
			} else {
				domainInputMode = 'custom';
			}
		} else if ((status?.available_domains.length ?? 0) === 0) {
			domainInputMode = 'custom';
		}
	}

	async function startCFTunnel(profileName: string) {
		if (!profileName) return;
		cfStartingTunnel = true;
		errorMsg = null;
		try {
			await api.controlCFProfile(profileName, 'start');
			toast.success(t('modals.panelDomain.cfStartedToast', { profile: profileName }));
			await loadStatus();
			onChanged?.();
		} catch (err) {
			errorMsg =
				err instanceof ApiError || err instanceof Error ? err.message : t('modals.panelDomain.cfStartFailed');
		} finally {
			cfStartingTunnel = false;
		}
	}

	async function startOrcaService() {
		startingOrca = true;
		errorMsg = null;
		try {
			await api.controlService('orca', 'start');
			toast.success(t('modals.orcaDomain.startingOrcaToast'));
			await loadStatus();
			onChanged?.();
		} catch (err) {
			errorMsg =
				err instanceof ApiError || err instanceof Error ? err.message : t('modals.orcaDomain.startOrcaFailed');
		} finally {
			startingOrca = false;
		}
	}

	async function switchToDomainPairing() {
		switchingPairing = true;
		errorMsg = null;
		try {
			await api.saveOrcaPairing({ mode: 'domain' });
			toast.success(t('modals.orcaDomain.pairingSwitchedToast'));
			await loadStatus();
			onChanged?.();
		} catch (err) {
			errorMsg =
				err instanceof ApiError || err instanceof Error
					? err.message
					: t('modals.orcaDomain.pairingSwitchFailed');
		} finally {
			switchingPairing = false;
		}
	}

	async function bindOrcaURL(
		target: string,
		targetSSLMode: typeof sslMode,
		targetCFProfile?: string
	) {
		busy = true;
		errorMsg = null;
		try {
			const res = await cp.runWithSudoRetry(t('modals.orcaDomain.sudoPrompt'), (sudoPass) =>
				api.bindOrcaDomain({
					domain: target,
					ssl_mode: targetSSLMode,
					cf_profile: targetCFProfile || undefined,
					email: targetSSLMode === 'letsencrypt' ? sslEmail.trim() : undefined,
					sync_dns: syncDNS,
					use_for_pairing: useForPairing,
					sudo_pass: sudoPass
				})
			);
			if (!res) return;

			if (res.status === 'started') {
				open = false;
				cp.openTerminal(t('modals.orcaDomain.bindTaskLabel', { domain: target }));
				toast.success(t('modals.orcaDomain.bindStartedTitle'), {
					description: t('modals.orcaDomain.bindStartedDesc')
				});
			} else {
				toast.success(t('modals.orcaDomain.bindSaved', { domain: target }));
				if (res.dns_warning) {
					toast.warning(res.dns_warning);
				}
				await loadStatus();
				onChanged?.();
			}
		} catch (err) {
			errorMsg =
				err instanceof ApiError || err instanceof Error ? err.message : t('modals.orcaDomain.bindErrorFallback');
		} finally {
			busy = false;
		}
	}

	async function handleBindSubmit(e: SubmitEvent) {
		e.preventDefault();
		const target = resolvedDomain;
		if (!target) {
			errorMsg = t('modals.orcaDomain.domainRequired');
			return;
		}
		await bindOrcaURL(target, sslMode, sslMode === 'cloudflare' ? selectedCFProfile : undefined);
	}

	async function handleUnbind() {
		const targetName =
			activeExistingDomain || status?.detected_cf_exposure?.public_host || 'orca domain';
		const ok = await cp.confirm({
			title: t('modals.orcaDomain.unbindConfirmTitle'),
			description: t('modals.orcaDomain.unbindConfirmDesc', {
				domain: targetName,
				port: status?.orca_port ?? 6768
			}),
			confirmText: t('modals.orcaDomain.unbindConfirmBtn'),
			destructive: true
		});
		if (!ok) return;

		busy = true;
		errorMsg = null;
		try {
			const res = await cp.runWithSudoRetry(t('modals.orcaDomain.unbindSudoPrompt'), (sudoPass) =>
				api.unbindOrcaDomain(true, sudoPass)
			);
			if (!res) return;
			const dnsNote =
				res.dns_records_deleted && res.dns_records_deleted > 0
					? t('modals.orcaDomain.unbindDnsNote', { count: res.dns_records_deleted })
					: '';
			toast.success(t('modals.orcaDomain.unbindSuccess', { dnsNote }));
			await loadStatus();
			onChanged?.();
		} catch (err) {
			errorMsg =
				err instanceof ApiError || err instanceof Error
					? err.message
					: t('modals.orcaDomain.unbindErrorFallback');
		} finally {
			busy = false;
		}
	}

	async function copyText(val: string) {
		try {
			await navigator.clipboard.writeText(val);
			toast.success(t('modals.panelDomain.urlCopied'));
		} catch {
			toast.error(t('modals.panelDomain.urlCopyFailed'));
		}
	}

	function formatExpiry(iso?: string): string {
		if (!iso) return '';
		return i18n.formatDate(iso, { day: '2-digit', month: 'short', year: 'numeric' });
	}
</script>

<Dialog.Root bind:open>
	<Dialog.Content class="flex max-h-[90dvh] flex-col gap-4 overflow-y-auto sm:max-w-xl">
		<Dialog.Header>
			<Dialog.Title class="flex items-center gap-2">
				<GlobeIcon class="size-4 text-primary" />
				<span>{t('modals.orcaDomain.title')}</span>
			</Dialog.Title>
			<Dialog.Description>
				{t('modals.orcaDomain.description', { port: status?.orca_port ?? 6768 })}
			</Dialog.Description>
		</Dialog.Header>

		{#if errorMsg}
			<Alert.Root variant="destructive" class="py-2.5">
				<AlertCircleIcon class="size-4" />
				<Alert.Description class="text-xs">{errorMsg}</Alert.Description>
			</Alert.Root>
		{/if}

		{#if loading && !status}
			<div class="flex items-center justify-center py-6 text-sm">
				<Spinner class="mr-2 size-4" />
				{t('modals.orcaDomain.loadingStatus')}
			</div>
		{:else if status}
			{#if activeExistingDomain}
				{@const isFormalBound = Boolean(status.bound)}
				{@const cfExp = status.detected_cf_exposure}
				{@const cardURL = status.domain_url || status.detected_proxy_url || ''}
				{@const effectiveWebClientURL =
					status.domain_web_client_url ||
					(status.web_client_available !== false && cardURL && status.pairing_url
						? `${cardURL}/web-index.html#pairing=${encodeURIComponent(status.pairing_url)}`
						: '') ||
					status.web_client_url ||
					''}
				{@const wsURL = status.ws_url || ''}
				{@const rawProvider = status.ssl_provider || status.detected_proxy_ssl_provider || ''}
				{@const cardProvider =
					cfExp && (rawProvider === 'cloudflare' || rawProvider === '')
						? t('modals.panelDomain.cfProviderTag', { profile: cfExp.profile || 'default' })
						: rawProvider === 'cloudflare'
							? t('modals.panelDomain.cfProviderTag', { profile: status.cf_profile || 'default' })
							: rawProvider}
				{@const cardHasSSL = isFormalBound
					? status.ssl_enabled
					: Boolean(cardProvider || cardURL.startsWith('https://'))}
				{@const isCFMode = status.ssl_mode === 'cloudflare' || Boolean(cfExp)}

				<div class="space-y-3 rounded-lg border bg-muted/40 p-3.5 text-xs">
					<div class="flex flex-wrap items-center justify-between gap-2">
						<div class="flex items-center gap-2">
							<ShieldCheckIcon class="size-4 text-emerald-500" />
							<span class="font-semibold">
								{isFormalBound
									? t('modals.orcaDomain.boundDomainLabel', { domain: status.domain })
									: t('modals.orcaDomain.detectedDomainLabel', {
											port: status.orca_port,
											domain: status.detected_proxy_domain ?? ''
										})}
							</span>
						</div>
						<div class="flex flex-wrap items-center gap-1.5">
							<Badge variant={cardHasSSL ? 'default' : 'secondary'} class="text-[11px]">
								{cardHasSSL ? `HTTPS (${cardProvider || 'SSL'})` : 'HTTP'}
							</Badge>
							{#if cfExp}
								<Badge variant={cfExp.active ? 'default' : 'outline'} class="text-[11px]">
									{cfExp.active
										? t('modals.panelDomain.cfTunnelActiveBadge')
										: t('modals.panelDomain.cfTunnelInactiveBadge')}
								</Badge>
							{/if}
							{#if isFormalBound}
								<Badge
									variant={status.pairing_address_mode === 'domain' ? 'default' : 'outline'}
									class="text-[11px]"
								>
									{status.pairing_address_mode === 'domain'
										? t('modals.orcaDomain.pairingUsingDomainBadge')
										: t('modals.orcaDomain.pairingUsingOtherBadge', {
												mode: status.pairing_address_mode
											})}
								</Badge>
							{:else}
								<Badge variant="outline" class="text-[11px]">
									{t('modals.orcaDomain.proxyPortBadge', { port: status.orca_port })}
								</Badge>
							{/if}
						</div>
					</div>

					{#if cardURL}
						<div class="space-y-1">
							<div class="text-[11px] font-medium text-muted-foreground">
								{t('modals.orcaDomain.domainUrlLabel')}
							</div>
							<div class="flex flex-wrap items-center gap-2">
								<code class="min-w-0 flex-1 truncate rounded border bg-background px-2 py-1 font-mono">
									{cardURL}
								</code>
								<Button size="sm" variant="outline" class="h-7 px-2 text-xs" onclick={() => copyText(cardURL)}>
									<CopyIcon class="size-3.5" />
									{t('common.actions.copy')}
								</Button>
								<Button size="sm" variant="outline" class="h-7 px-2 text-xs" href={cardURL} target="_blank" rel="noopener">
									<ExternalLinkIcon class="size-3.5" />
									{t('common.actions.open')}
								</Button>
							</div>
						</div>
					{/if}

					{#if wsURL}
						<div class="space-y-1">
							<div class="text-[11px] font-medium text-muted-foreground">
								{t('modals.orcaDomain.wsUrlLabel')}
							</div>
							<div class="flex flex-wrap items-center gap-2">
								<code class="min-w-0 flex-1 truncate rounded border bg-background px-2 py-1 font-mono">
									{wsURL}
								</code>
								<Button size="sm" variant="outline" class="h-7 px-2 text-xs" onclick={() => copyText(wsURL)}>
									<CopyIcon class="size-3.5" />
									{t('common.actions.copy')}
								</Button>
							</div>
						</div>
					{/if}

					{#if status.orca_active && effectiveWebClientURL}
						<div class="space-y-1">
							<div class="text-[11px] font-medium text-muted-foreground">
								{t('modals.orcaDomain.webClientPairingLabel')}
							</div>
							<div class="flex flex-wrap items-center gap-2">
								<code class="min-w-0 flex-1 truncate rounded border bg-background px-2 py-1 font-mono">
									{effectiveWebClientURL}
								</code>
								<Button
									size="sm"
									variant="outline"
									class="h-7 px-2 text-xs"
									onclick={() => copyText(effectiveWebClientURL)}
								>
									<CopyIcon class="size-3.5" />
									{t('common.actions.copy')}
								</Button>
								<Button
									size="sm"
									class="h-7 px-2 text-xs"
									href={effectiveWebClientURL}
									target="_blank"
									rel="noopener noreferrer"
								>
									<ExternalLinkIcon class="size-3.5" />
									{t('modals.orcaDomain.openWebClientBtn')}
								</Button>
							</div>
						</div>
					{:else if status.orca_active && status.web_client_available === false}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="flex flex-wrap items-center justify-between gap-2 text-xs leading-relaxed">
								<span>{t('modals.orcaDomain.webClientMissingWarn')}</span>
								<Button
									type="button"
									size="sm"
									variant="outline"
									class="h-7 text-xs"
									onclick={() => {
										open = false;
										cp.triggerInstall(status?.orca_mode === 'headless' ? 'orca-headless' : 'orca-update');
									}}
								>
									{t('modals.orcaDomain.repairWebClientBtn')}
								</Button>
							</Alert.Description>
						</Alert.Root>
					{/if}

					{#if status.ssl_expires_at}
						<p class="text-muted-foreground">
							{t('modals.panelDomain.sslExpires')}
							<strong class="text-foreground">{formatExpiry(status.ssl_expires_at)}</strong>
							{#if typeof status.ssl_days_left === 'number'}
								{t('modals.panelDomain.daysRemaining', { days: status.ssl_days_left })}
							{/if}
						</p>
					{/if}

					{#if cfExp && !cfExp.active}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="flex flex-wrap items-center justify-between gap-2 text-xs leading-relaxed">
								<span>{t('modals.panelDomain.cfInactiveWarning', { profile: cfExp.profile })}</span>
								{#if cfExp.profile}
									<Button
										type="button"
										size="sm"
										variant="outline"
										class="h-7 text-xs"
										disabled={cfStartingTunnel}
										onclick={() => void startCFTunnel(cfExp.profile)}
									>
										{#if cfStartingTunnel}
											<Spinner class="size-3.5" />
										{:else}
											<PlayIcon class="size-3.5" />
										{/if}
										{t('modals.panelDomain.cfStartTunnelBtn')}
									</Button>
								{/if}
							</Alert.Description>
						</Alert.Root>
					{:else if isCFMode && !cfExp}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="text-xs leading-relaxed">
								{t('modals.orcaDomain.cfMissingRouteWarn', { port: status.orca_port })}
							</Alert.Description>
						</Alert.Root>
					{/if}

					{#if !status.orca_active}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="flex flex-wrap items-center justify-between gap-2 text-xs leading-relaxed">
								<span>{t('modals.orcaDomain.orcaInactiveWarn')}</span>
								<Button
									type="button"
									size="sm"
									variant="outline"
									class="h-7 text-xs"
									disabled={startingOrca}
									onclick={() => void startOrcaService()}
								>
									{#if startingOrca}
										<Spinner class="size-3.5" />
									{:else}
										<PlayIcon class="size-3.5" />
									{/if}
									{t('modals.orcaDomain.startOrcaBtn')}
								</Button>
							</Alert.Description>
						</Alert.Root>
					{:else if !cfExp || cfExp.active}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="text-xs leading-relaxed">
								{t('modals.orcaDomain.portInUseAlert', { port: status.orca_port, domain: activeExistingDomain })}
							</Alert.Description>
						</Alert.Root>
					{/if}

					<div class="flex flex-wrap items-center justify-between gap-2 pt-1">
						<div class="flex flex-wrap items-center gap-2">
							{#if status.pairing_address_mode !== 'domain'}
								<Button
									type="button"
									variant="outline"
									size="sm"
									class="h-7 text-xs"
									disabled={busy || switchingPairing}
									onclick={() => void switchToDomainPairing()}
								>
									{#if switchingPairing}
										<Spinner class="size-3.5" />
									{/if}
									{t('modals.orcaDomain.useForPairingNowBtn')}
								</Button>
							{/if}
							{#if onOpenPairing}
								<Button
									type="button"
									variant="outline"
									size="sm"
									class="h-7 text-xs"
									onclick={() => {
										open = false;
										onOpenPairing?.();
									}}
								>
									<QrCodeIcon class="size-3.5" />
									{t('modals.orcaDomain.openPairingQrBtn')}
								</Button>
							{/if}
						</div>

						<Button
							type="button"
							variant="destructive"
							size="sm"
							class="h-7 text-xs"
							disabled={busy}
							onclick={handleUnbind}
						>
							<Trash2Icon class="size-3.5" />
							{t('modals.orcaDomain.removeDomainDnsBtn')}
						</Button>
					</div>
				</div>

				<Dialog.Footer>
					<Button type="button" variant="outline" onclick={() => (open = false)} disabled={busy}>
						{t('common.actions.close')}
					</Button>
				</Dialog.Footer>
			{:else if status.detected_cf_exposure}
				{@const detCF = status.detected_cf_exposure}
				{@const detWebClientURL =
					status.domain_web_client_url ||
					(status.web_client_available !== false && detCF.url && status.pairing_url
						? `${detCF.url}/web-index.html#pairing=${encodeURIComponent(status.pairing_url)}`
						: '') ||
					''}
				<div class="space-y-3 rounded-lg border bg-muted/40 p-3.5 text-xs">
					<div class="flex flex-wrap items-center justify-between gap-2">
						<div class="flex items-center gap-2">
							<CloudIcon class="size-4 text-sky-500" />
							<span class="font-semibold">
								{t('modals.orcaDomain.cfDetectedRouteTitle', {
									port: status.orca_port,
									domain: detCF.public_host
								})}
							</span>
						</div>
						<div class="flex flex-wrap items-center gap-1.5">
							<Badge variant="default" class="text-[11px]">
								{t('modals.panelDomain.cfProviderTag', { profile: detCF.profile || 'default' })}
							</Badge>
							<Badge variant={detCF.active ? 'default' : 'secondary'} class="text-[11px]">
								{detCF.active
									? t('modals.panelDomain.cfTunnelActiveBadge')
									: t('modals.panelDomain.cfTunnelInactiveBadge')}
							</Badge>
						</div>
					</div>

					<p class="leading-relaxed text-muted-foreground">
						{t('modals.orcaDomain.cfDetectedRouteDesc', {
							profile: detCF.profile || 'default',
							domain: detCF.public_host,
							service: detCF.service_url || `http://127.0.0.1:${status.orca_port}`
						})}
					</p>

					<div class="flex flex-wrap items-center gap-2">
						<code class="min-w-0 flex-1 truncate rounded border bg-background px-2 py-1 font-mono">{detCF.url}</code>
						<Button size="sm" variant="outline" class="h-7 px-2 text-xs" onclick={() => copyText(detCF.url)}>
							<CopyIcon class="size-3.5" />
							{t('common.actions.copy')}
						</Button>
						<Button size="sm" variant="outline" class="h-7 px-2 text-xs" href={detCF.url} target="_blank" rel="noopener">
							<ExternalLinkIcon class="size-3.5" />
							{t('common.actions.open')}
						</Button>
					</div>

					{#if status.orca_active && detWebClientURL}
						<div class="space-y-1">
							<div class="text-[11px] font-medium text-muted-foreground">
								{t('modals.orcaDomain.webClientPairingLabel')}
							</div>
							<div class="flex flex-wrap items-center gap-2">
								<code class="min-w-0 flex-1 truncate rounded border bg-background px-2 py-1 font-mono">
									{detWebClientURL}
								</code>
								<Button
									size="sm"
									variant="outline"
									class="h-7 px-2 text-xs"
									onclick={() => copyText(detWebClientURL)}
								>
									<CopyIcon class="size-3.5" />
									{t('common.actions.copy')}
								</Button>
								<Button
									size="sm"
									class="h-7 px-2 text-xs"
									href={detWebClientURL}
									target="_blank"
									rel="noopener noreferrer"
								>
									<ExternalLinkIcon class="size-3.5" />
									{t('modals.orcaDomain.openWebClientBtn')}
								</Button>
							</div>
						</div>
					{:else if status.orca_active && status.web_client_available === false}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="flex flex-wrap items-center justify-between gap-2 text-xs leading-relaxed">
								<span>{t('modals.orcaDomain.webClientMissingWarn')}</span>
								<Button
									type="button"
									size="sm"
									variant="outline"
									class="h-7 text-xs"
									onclick={() => {
										open = false;
										cp.triggerInstall(status?.orca_mode === 'headless' ? 'orca-headless' : 'orca-update');
									}}
								>
									{t('modals.orcaDomain.repairWebClientBtn')}
								</Button>
							</Alert.Description>
						</Alert.Root>
					{/if}

					{#if !detCF.active && detCF.profile}
						<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="flex flex-wrap items-center justify-between gap-2 text-xs leading-relaxed">
								<span>{t('modals.panelDomain.cfInactiveWarning', { profile: detCF.profile })}</span>
								<Button
									type="button"
									size="sm"
									variant="outline"
									class="h-7 text-xs"
									disabled={cfStartingTunnel}
									onclick={() => void startCFTunnel(detCF.profile)}
								>
									{#if cfStartingTunnel}
										<Spinner class="size-3.5" />
									{:else}
										<PlayIcon class="size-3.5" />
									{/if}
									{t('modals.panelDomain.cfStartTunnelBtn')}
								</Button>
							</Alert.Description>
						</Alert.Root>
					{/if}

					<label class="flex items-center gap-2 pt-0.5">
						<Checkbox bind:checked={useForPairing} />
						<span>{t('modals.orcaDomain.useForPairingCheck', { domain: detCF.public_host })}</span>
					</label>

					<div class="flex flex-wrap items-center justify-between gap-2 pt-1">
						<Button
							type="button"
							variant="destructive"
							size="sm"
							class="h-7 text-xs"
							disabled={busy}
							onclick={handleUnbind}
						>
							<Trash2Icon class="size-3.5" />
							{t('modals.panelDomain.cfRemoveDetectedBtn')}
						</Button>
						<Button
							type="button"
							size="sm"
							class="h-7 text-xs"
							disabled={busy}
							onclick={() => void bindOrcaURL(detCF.public_host, 'external', detCF.profile)}
						>
							{#if busy}
								<Spinner class="size-3.5" />
							{:else}
								<ShieldCheckIcon class="size-3.5" />
							{/if}
							{t('modals.panelDomain.cfBindDetectedBtn')}
						</Button>
					</div>
				</div>

				<Dialog.Footer>
					<Button type="button" variant="outline" onclick={() => (open = false)} disabled={busy}>
						{t('common.actions.close')}
					</Button>
				</Dialog.Footer>
			{:else}
				<form onsubmit={handleBindSubmit} class="space-y-4">
					<div
						class={`space-y-2 rounded-lg border p-3 text-xs ${
							cfHasAPI
								? 'border-sky-500/35 bg-sky-500/5'
								: 'border-amber-500/35 bg-amber-500/5'
						}`}
					>
						<div class="flex flex-wrap items-center justify-between gap-2">
							<div class="flex items-center gap-2 font-semibold">
								<CloudIcon class={`size-4 ${cfHasAPI ? 'text-sky-500' : 'text-amber-500'}`} />
								<span>{t('modals.panelDomain.cfPanelDetectTitle')}</span>
							</div>
							<div class="flex flex-wrap items-center gap-1.5">
								{#if cfProfiles.length > 0}
									<Badge variant={cfHasAPI ? 'default' : 'secondary'} class="text-[11px]">
										{cfHasAPI
											? t('modals.panelDomain.cfDetectedReadyBadge')
											: t('modals.panelDomain.cfDetectedNoApiBadge')}
									</Badge>
									{#if selectedCFProfileInfo}
										<Badge variant={selectedCFProfileInfo.active ? 'default' : 'outline'} class="text-[11px]">
											{selectedCFProfileInfo.active
												? t('modals.panelDomain.cfTunnelActiveBadge')
												: t('modals.panelDomain.cfTunnelInactiveBadge')}
										</Badge>
									{/if}
								{/if}
							</div>
						</div>
						{#if cfHasAPI}
							<p class="leading-relaxed text-muted-foreground">
								{t('modals.orcaDomain.cfReadyDesc', { port: status.orca_port })}
							</p>
						{:else if cfProfiles.length > 0}
							<div class="flex flex-wrap items-center justify-between gap-2 leading-relaxed text-muted-foreground">
								<span>
									{t('modals.orcaDomain.cfNoApiDesc', {
										profiles: cfProfiles.map((p) => p.name).join(', ')
									})}
								</span>
								<Button
									size="sm"
									variant="outline"
									class="h-7 shrink-0 text-xs"
									href="/cloudflare"
									onclick={() => (open = false)}
								>
									<ExternalLinkIcon class="size-3.5" />
									{t('modals.panelDomain.cfOpenSettingsLink')}
								</Button>
							</div>
						{:else}
							<div class="flex flex-wrap items-center justify-between gap-2 leading-relaxed text-muted-foreground">
								<span>{t('modals.orcaDomain.cfNoProfileDesc')}</span>
								<Button
									size="sm"
									variant="outline"
									class="h-7 shrink-0 text-xs"
									href="/cloudflare"
									onclick={() => (open = false)}
								>
									<ExternalLinkIcon class="size-3.5" />
									{t('modals.panelDomain.cfOpenSettingsLink')}
								</Button>
							</div>
						{/if}
					</div>

					<Field>
						<FieldLabel>{t('modals.panelDomain.sslModeLabel')}</FieldLabel>
						<NativeSelect.Root
							value={sslMode}
							class="w-full"
							onchange={(e) => handleSSLModeChange(e.currentTarget.value as typeof sslMode)}
						>
							{#if cfHasAPI}
								<NativeSelect.Option value="cloudflare">
									{t('modals.panelDomain.sslModeCloudflare')}
								</NativeSelect.Option>
							{/if}
							{#if status.server_mode === 'edge'}
								<NativeSelect.Option value="edge">
									{t('modals.panelDomain.sslModeEdge')}
								</NativeSelect.Option>
							{:else}
								<NativeSelect.Option value="letsencrypt">
									{t('modals.panelDomain.sslModeLetsencrypt')}
								</NativeSelect.Option>
							{/if}
							<NativeSelect.Option value="local">
								{t('modals.panelDomain.sslModeLocal')}
							</NativeSelect.Option>
							<NativeSelect.Option value="external">
								{t('modals.panelDomain.sslModeExternal')}
							</NativeSelect.Option>
							<NativeSelect.Option value="none">
								{t('modals.panelDomain.sslModeNone')}
							</NativeSelect.Option>
						</NativeSelect.Root>
						{#if status.server_mode === 'edge' && sslMode === 'edge'}
							<FieldDescription>
								{#if status.edge_configured}
									{t('modals.panelDomain.sslEdgeHelpConfigured', { ip: status.public_ip || 'Gateway' })}
								{:else}
									{t('modals.panelDomain.sslEdgeHelpUnconfigured')}
								{/if}
							</FieldDescription>
						{/if}
					</Field>

					{#if sslMode === 'cloudflare' && cfReadyProfiles.length > 0}
						<Field>
							<FieldLabel>{t('modals.panelDomain.cfProfileLabel')}</FieldLabel>
							<div class="flex flex-wrap items-center gap-2">
								<NativeSelect.Root
									value={selectedCFProfile}
									class="min-w-0 flex-1"
									onchange={(e) => handleCFProfileChange(e.currentTarget.value)}
								>
									{#each cfReadyProfiles as prof (prof.name)}
										<NativeSelect.Option value={prof.name}>
											{prof.name}{prof.tunnel_name ? ` (${prof.tunnel_name})` : ''} · {prof.active
												? t('modals.panelDomain.cfTunnelActiveBadge')
												: t('modals.panelDomain.cfTunnelInactiveBadge')}
										</NativeSelect.Option>
									{/each}
								</NativeSelect.Root>
								{#if selectedCFProfileInfo && !selectedCFProfileInfo.active}
									<Button
										type="button"
										size="sm"
										variant="outline"
										class="h-8 shrink-0 text-xs"
										disabled={cfStartingTunnel}
										onclick={() => void startCFTunnel(selectedCFProfileInfo.name)}
									>
										{#if cfStartingTunnel}
											<Spinner class="size-3.5" />
										{:else}
											<PlayIcon class="size-3.5" />
										{/if}
										{t('modals.panelDomain.cfStartTunnelBtn')}
									</Button>
								{/if}
							</div>
							{#if cfZonesLoading}
								<p class="mt-1 flex items-center gap-1.5 text-[11px] text-muted-foreground">
									<Spinner class="size-3" />
									{t('modals.panelDomain.cfZonesLoading')}
								</p>
							{:else if cfZonesError}
								<p class="mt-1 text-[11px] text-amber-600 dark:text-amber-400">{cfZonesError}</p>
							{:else if availableCFZoneNames.length === 0}
								<p class="mt-1 text-[11px] text-muted-foreground">{t('modals.panelDomain.cfZonesEmpty')}</p>
							{/if}
						</Field>

						{#if selectedCFProfileInfo && !selectedCFProfileInfo.active}
							<Alert.Root class="border-amber-500/40 bg-amber-500/10 py-2.5">
								<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
								<Alert.Description class="text-xs leading-relaxed">
									{t('modals.panelDomain.cfInactiveWarning', { profile: selectedCFProfileInfo.name })}
								</Alert.Description>
							</Alert.Root>
						{/if}
					{/if}

					{#if activeRootDomains.length > 0}
						<div class="grid grid-cols-2 gap-1.5 rounded-lg border bg-muted/30 p-1">
							<button
								type="button"
								class={`rounded-md px-3 py-1.5 text-xs font-medium transition-colors ${
									domainInputMode === 'subdomain'
										? 'bg-background text-foreground shadow-xs'
										: 'text-muted-foreground hover:text-foreground'
								}`}
								onclick={() => (domainInputMode = 'subdomain')}
							>
								{t('modals.panelDomain.tabSubdomain')}
							</button>
							<button
								type="button"
								class={`rounded-md px-3 py-1.5 text-xs font-medium transition-colors ${
									domainInputMode === 'custom'
										? 'bg-background text-foreground shadow-xs'
										: 'text-muted-foreground hover:text-foreground'
								}`}
								onclick={() => (domainInputMode = 'custom')}
							>
								{t('modals.panelDomain.tabCustom')}
							</button>
						</div>
					{/if}

					{#if domainInputMode === 'subdomain' && activeRootDomains.length > 0}
						<div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
							<Field>
								<FieldLabel for="od-sub-prefix">{t('modals.panelDomain.subPrefixLabel')}</FieldLabel>
								<Input
									id="od-sub-prefix"
									bind:value={subPrefix}
									placeholder="orca"
									class="font-mono text-xs"
									required
								/>
							</Field>
							<Field>
								<FieldLabel>{t('modals.panelDomain.parentDomainLabel')}</FieldLabel>
								{#if sslMode === 'cloudflare'}
									<NativeSelect.Root bind:value={cfZoneRoot} class="w-full">
										{#each activeRootDomains as dom (dom)}
											<NativeSelect.Option value={dom}>{dom}</NativeSelect.Option>
										{/each}
									</NativeSelect.Root>
								{:else}
									<NativeSelect.Root bind:value={rootZone} class="w-full">
										{#each activeRootDomains as dom (dom)}
											<NativeSelect.Option value={dom}>{dom}</NativeSelect.Option>
										{/each}
									</NativeSelect.Root>
								{/if}
							</Field>
						</div>
					{:else}
						<Field>
							<FieldLabel for="od-custom-domain">{t('modals.orcaDomain.customDomainLabel')}</FieldLabel>
							<Input
								id="od-custom-domain"
								bind:value={customDomain}
								placeholder={t('modals.orcaDomain.customDomainPlaceholder')}
								class="font-mono text-xs"
								required
							/>
							<FieldDescription>
								{t('modals.orcaDomain.customDomainHelp')}
							</FieldDescription>
						</Field>
					{/if}

					{#if resolvedDomain}
						<div class="space-y-1.5 rounded-md border bg-muted/30 px-3 py-2 text-xs">
							<div>
								{sslMode === 'cloudflare'
									? t('modals.panelDomain.cfRouteTargetPreview')
									: t('modals.panelDomain.forwardingTarget')}
								<code class="font-mono font-semibold">
									{sslMode === 'none' ? 'http' : 'https'}://{resolvedDomain}
								</code>
								→ <code class="font-mono">http://127.0.0.1:{status.orca_port}</code>
							</div>
							{#if sslMode === 'cloudflare'}
								{#if cfHostChecking}
									<div class="flex items-center gap-1.5 text-[11px] text-muted-foreground">
										<Spinner class="size-3" />
										{t('modals.panelDomain.cfHostChecking')}
									</div>
								{:else if cfHostCheck}
									<div
										class={`flex items-start gap-1.5 text-[11px] ${
											hasCFHostConflict
												? 'text-destructive'
												: 'text-emerald-600 dark:text-emerald-400'
										}`}
									>
										{#if hasCFHostConflict}
											<AlertCircleIcon class="mt-0.5 size-3.5 shrink-0" />
										{:else}
											<CheckCircle2Icon class="mt-0.5 size-3.5 shrink-0" />
										{/if}
										<span>{cfHostCheck.check_error || cfHostCheck.message}</span>
									</div>
								{/if}
							{/if}
						</div>
					{/if}

					{#if sslMode === 'letsencrypt'}
						<Field>
							<FieldLabel for="od-ssl-email">{t('modals.panelDomain.sslEmailLabel')}</FieldLabel>
							<Input
								id="od-ssl-email"
								type="email"
								bind:value={sslEmail}
								placeholder="admin@yourdomain.com"
								class="text-xs"
							/>
						</Field>
					{/if}

					<div class="space-y-2 text-xs">
						<label class="flex items-center gap-2">
							<Checkbox bind:checked={useForPairing} />
							<span>
								{t('modals.orcaDomain.useForPairingCheck', {
									domain: resolvedDomain || 'orca.yourdomain.com'
								})}
							</span>
						</label>
						{#if status.server_mode === 'vps' && sslMode !== 'external' && sslMode !== 'cloudflare'}
							<label class="flex items-center gap-2">
								<Checkbox bind:checked={syncDNS} />
								<span>{t('modals.panelDomain.syncDnsCheck', { ip: status.public_ip || 'VPS IP' })}</span>
							</label>
						{/if}
					</div>

					<Dialog.Footer>
						<Button type="button" variant="outline" onclick={() => (open = false)} disabled={busy}>
							{t('common.actions.close')}
						</Button>
						<Button type="submit" disabled={busy || !resolvedDomain || hasCFHostConflict}>
							{#if busy}
								<Spinner class="size-4" />
								{t('modals.panelDomain.preparingBtn')}
							{:else}
								{t('modals.panelDomain.bindApplyBtn')}
							{/if}
						</Button>
					</Dialog.Footer>
				</form>
			{/if}
		{/if}
	</Dialog.Content>
</Dialog.Root>
