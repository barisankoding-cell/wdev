<script lang="ts">
	import { onMount } from 'svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import * as Field from '#lib/components/ui/field/index.js';
	import * as ToggleGroup from '#lib/components/ui/toggle-group/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Separator } from '#lib/components/ui/separator/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import { Spinner } from '#lib/components/ui/spinner/index.js';
	import StatusBadge from '#lib/components/shared/StatusBadge.svelte';
	import OrcaCommitAiModal from '#lib/components/modals/OrcaCommitAiModal.svelte';
	import OrcaDomainModal from '#lib/components/modals/OrcaDomainModal.svelte';
	import OrcaPairingModal from '#lib/components/modals/OrcaPairingModal.svelte';
	import { api } from '#lib/api/client.js';
	import { t } from '#lib/i18n/index.svelte.js';
	import { cp } from '#lib/stores/control-plane.svelte.js';
	import type { WorkspaceStatus } from '#lib/types/api.js';
	import { toast } from 'svelte-sonner';
	import AlertCircleIcon from '@lucide/svelte/icons/alert-circle';
	import RefreshCwIcon from '@lucide/svelte/icons/refresh-cw';
	import ExternalLinkIcon from '@lucide/svelte/icons/external-link';
	import GlobeIcon from '@lucide/svelte/icons/globe';
	import QrCodeIcon from '@lucide/svelte/icons/qr-code';
	import PlayIcon from '@lucide/svelte/icons/play';
	import SquareIcon from '@lucide/svelte/icons/square';
	import RotateCwIcon from '@lucide/svelte/icons/rotate-cw';
	import ArrowUpCircleIcon from '@lucide/svelte/icons/arrow-up-circle';
	import TerminalIcon from '@lucide/svelte/icons/terminal';
	import Trash2Icon from '@lucide/svelte/icons/trash-2';
	import SparklesIcon from '@lucide/svelte/icons/sparkles';
	import ChevronDownIcon from '@lucide/svelte/icons/chevron-down';
	import MonitorIcon from '@lucide/svelte/icons/monitor';

	let workspace = $state<WorkspaceStatus | null>(null);
	let loading = $state(true);
	let refreshing = $state(false);
	let orcaActionPending = $state<'start' | 'stop' | 'restart' | null>(null);
	let pairModalOpen = $state(false);
	let domainModalOpen = $state(false);
	let commitAiModalOpen = $state(false);

	async function loadWorkspace(forceRefresh = false) {
		if (forceRefresh) refreshing = true;
		else if (!workspace) loading = true;

		try {
			workspace = await api.getWorkspaceStatus(forceRefresh);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('workspace.loadFailed'));
		} finally {
			loading = false;
			refreshing = false;
		}
	}

	onMount(() => loadWorkspace(false));

	$effect(() => {
		if (cp.refreshTick > 0) loadWorkspace(false);
	});

	async function controlOrca(action: 'start' | 'stop' | 'restart') {
		orcaActionPending = action;
		try {
			await api.controlService('orca', action);
			toast.success(
				t('workspace.orcaActionSuccess', {
					action: t(`workspace.actionVerbs.${action}`)
				})
			);
			await loadWorkspace(false);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('workspace.orcaActionFailed'));
		} finally {
			orcaActionPending = null;
		}
	}

	async function copyText(val: string, label: string) {
		if (!val || val === '-') return;
		try {
			await navigator.clipboard.writeText(val);
			toast.success(t('common.clipboard.copySuccess', { label }));
		} catch {
			toast.error(t('common.clipboard.copyFailed', { label }));
		}
	}

	function activeZshThemeKey(theme: string): string {
		if (theme.includes('powerlevel10k')) return 'zsh-p10k';
		if (theme.includes('agnoster')) return 'zsh-agnoster';
		if (theme.includes('robbyrussell')) return 'zsh-robbyrussell';
		return '';
	}

	function pairingModeLabel(mode?: string): string {
		switch (mode) {
			case 'local':
				return t('workspace.pairModal.addressModeLocal');
			case 'vpn':
				return t('workspace.pairModal.addressModeVpn');
			case 'domain':
				return t('workspace.pairModal.addressModeDomain');
			case 'custom':
				return t('workspace.pairModal.addressModeCustom');
			default:
				return t('workspace.pairModal.addressModeAuto');
		}
	}

	function openPairModal() {
		pairModalOpen = true;
	}
</script>

<div class="flex flex-col gap-5 sm:gap-6">
	<div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
		<div>
			<h1 class="text-xl font-bold tracking-tight sm:text-2xl">{t('workspace.title')}</h1>
			<p class="text-sm text-muted-foreground">
				{t('workspace.subtitle')}
			</p>
		</div>
		<Button
			variant="outline"
			size="sm"
			class="w-full sm:w-auto"
			disabled={refreshing}
			onclick={() => loadWorkspace(true)}
		>
			{#if refreshing}
				<Spinner data-icon="inline-start" />
				{t('common.actions.loading')}
			{:else}
				<RefreshCwIcon data-icon="inline-start" />
				{t('common.actions.refresh')}
			{/if}
		</Button>
	</div>

	{#if loading || !workspace}
		<div class="grid gap-4 lg:grid-cols-2">
			<Skeleton class="h-80 w-full" />
			<Skeleton class="h-80 w-full" />
		</div>
	{:else}
		{@const orca = workspace.orca}
		{@const shell = workspace.shell}
		{@const isHeadless = (orca.mode || 'headless').toLowerCase() === 'headless'}
		{@const domainWebFallback =
			orca.active && orca.web_client_available !== false && orca.domain_url
				? orca.pairing_url
					? `${orca.domain_url}/web-index.html#pairing=${encodeURIComponent(orca.pairing_url)}`
					: orca.domain_url
				: ''}
		{@const workspaceWebClientUrl =
			orca.web_client_url || orca.domain_web_client_url || domainWebFallback}
		{@const selectedThemeKey = activeZshThemeKey(shell.active_theme || '')}

		<div class="grid gap-4 lg:grid-cols-2">
			<!-- Orca ADE Card -->
			<Card.Root class="flex flex-col justify-between">
				<Card.Header>
					<div class="flex flex-wrap items-start justify-between gap-2">
						<div>
							<Card.Title>{t('workspace.orca.title')}</Card.Title>
							<Card.Description>{t('workspace.orca.subtitle')}</Card.Description>
						</div>
						<div class="flex flex-wrap items-center gap-1.5">
							{#if orca.active}
								<StatusBadge
									tone="success"
									label={t('workspace.orca.runningStatus', {
										mode: isHeadless ? t('workspace.orca.modeShortHeadless') : t('workspace.orca.modeShortDesktop')
									})}
								/>
							{:else if orca.installed}
								<StatusBadge tone="destructive" label={t('common.status.stopped')} />
							{:else}
								<StatusBadge tone="neutral" label={t('common.status.notInstalled')} />
							{/if}
							{#if orca.has_update}
								<StatusBadge tone="warning" label={t('common.status.updateAvailable')} />
							{/if}
						</div>
					</div>
				</Card.Header>

				<Card.Content class="flex flex-col gap-4">
					<p class="text-xs leading-relaxed text-muted-foreground">
						{t('workspace.orca.description')}
					</p>

					<div class="flex flex-col gap-2 rounded-md border bg-muted/40 p-3 text-xs">
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.orca.installedVersion')}</span>
							<span class="font-mono font-semibold">
								{orca.version ? `v${orca.version}` : orca.installed ? t('common.status.installed') : t('common.status.notInstalled')}
							</span>
						</div>
						<Separator />
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.orca.latestRelease')}</span>
							<span class="font-mono font-medium">
								{orca.latest_version ? `v${orca.latest_version}` : '-'}
							</span>
						</div>
						<Separator />
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.orca.operationMode')}</span>
							<span class="text-right font-medium">
								{isHeadless ? t('workspace.orca.modeHeadlessLabel') : t('workspace.orca.modeDesktopLabel')}
							</span>
						</div>
						{#if orca.domain}
							<Separator />
							<div class="flex items-center justify-between gap-2">
								<span class="text-muted-foreground">{t('workspace.orca.publicDomain')}</span>
								<div class="flex min-w-0 flex-wrap items-center justify-end gap-1.5">
									{#if orca.domain_ssl_provider}
										<Badge variant="outline" class="shrink-0 uppercase">
											{orca.domain_ssl_provider}
										</Badge>
									{/if}
									{#if orca.domain_ssl_mode === 'cloudflare' && !orca.domain_cf_active}
										<Badge variant="outline" class="shrink-0 border-amber-500/40 text-amber-600 dark:text-amber-400">
											{t('workspace.orca.cfTunnelInactiveTag')}
										</Badge>
									{/if}
									<button
										type="button"
										class="truncate font-mono font-semibold text-primary hover:underline"
										onclick={() => (domainModalOpen = true)}
									>
										{orca.domain_url || orca.domain}
									</button>
								</div>
							</div>
						{/if}
						{#if orca.active}
							<Separator />
							<div class="flex items-center justify-between gap-2">
								<span class="text-muted-foreground">{t('workspace.orca.wsPort')}</span>
								<span class="font-mono font-semibold text-primary">{orca.port || 6768}</span>
							</div>
							{#if orca.endpoint}
								<Separator />
								<div class="flex items-center justify-between gap-2">
									<span class="text-muted-foreground">{t('workspace.orca.pairingEndpoint')}</span>
									<div class="flex min-w-0 items-center gap-1.5">
										<Badge variant="outline" class="shrink-0">
											{pairingModeLabel(orca.pairing_address_mode)}
										</Badge>
										<span class="truncate font-mono font-medium">{orca.endpoint}</span>
									</div>
								</div>
							{/if}
							{#if orca.pid}
								<Separator />
								<div class="flex items-center justify-between gap-2">
									<span class="text-muted-foreground">{t('workspace.orca.pid')}</span>
									<span class="font-mono">{orca.pid}</span>
								</div>
							{/if}
						{/if}
						{#if orca.commit_ai}
							<Separator />
							<div class="flex items-center justify-between gap-2">
								<span class="text-muted-foreground">{t('workspace.orca.commitAiAgent')}</span>
								<span class="text-right font-mono font-semibold">
									{#if orca.commit_ai.enabled}
										{orca.commit_ai.agent_label || orca.commit_ai.agent_id}
									{:else}
										{t('common.status.disabled')}
									{/if}
								</span>
							</div>
							{#if orca.commit_ai.enabled && orca.commit_ai.model_id}
								<Separator />
								<div class="flex items-center justify-between gap-2">
									<span class="text-muted-foreground">{t('workspace.orca.commitAiModel')}</span>
									<span class="max-w-[60%] truncate text-right font-mono font-medium">
										{orca.commit_ai.model_id}{orca.commit_ai.thinking_level ? ` (${orca.commit_ai.thinking_level})` : ''}
									</span>
								</div>
							{/if}
							<Separator />
							<div class="flex items-center justify-between gap-2">
								<span class="text-muted-foreground">{t('workspace.orca.commitTemplate')}</span>
								<span class="text-right font-medium">
									{orca.commit_ai.has_custom_prompt ? t('workspace.orca.templateCustom') : t('workspace.orca.templateDefault')}
									{#if orca.commit_ai.repo_override_count > 0}
										<span class="ml-1 text-amber-600 dark:text-amber-400">
											{t('workspace.orca.repoOverrideCount', { count: orca.commit_ai.repo_override_count })}
										</span>
									{/if}
								</span>
							</div>
							{#if orca.sync_status?.managed}
								<Separator />
								<div class="flex items-center justify-between gap-2">
									<span class="text-muted-foreground">{t('workspace.orca.commitAiSync')}</span>
									<span class="text-right font-medium">
										{#if orca.sync_status.in_sync}
											<span class="text-emerald-600 dark:text-emerald-400">{t('common.status.synced')}</span>
										{:else if orca.sync_status.state === 'blocked'}
											<span class="text-amber-600 dark:text-amber-400">{t('workspace.orca.syncBlocked')}</span>
										{:else}
											<span class="text-destructive">{t('common.status.needsSync')}</span>
										{/if}
									</span>
								</div>
							{/if}
						{/if}
					</div>
					{#if orca.active && !workspaceWebClientUrl && orca.web_client_available === false}
						<Alert.Root class="mt-3 border-amber-500/40 bg-amber-500/10 py-2.5">
							<AlertCircleIcon class="size-4 text-amber-600 dark:text-amber-400" />
							<Alert.Description class="flex flex-wrap items-center justify-between gap-2 text-xs leading-relaxed">
								<span>{t('workspace.orca.webClientMissingWarn')}</span>
								<Button
									size="sm"
									variant="outline"
									class="h-7 text-xs"
									onclick={() => cp.triggerInstall(isHeadless ? 'orca-headless' : 'orca-update')}
								>
									<ArrowUpCircleIcon data-icon="inline-start" />
									{t('workspace.orca.repairWebClientBtn')}
								</Button>
							</Alert.Description>
						</Alert.Root>
					{/if}
				</Card.Content>

				<Card.Footer class="flex flex-col items-stretch gap-2 sm:flex-row sm:items-center sm:justify-between">
					{#if orca.installed}
						<div class="flex min-w-0 flex-wrap items-center gap-2">
							{#if !orca.active}
								<Button
									size="sm"
									class="w-full sm:w-auto"
									disabled={Boolean(orcaActionPending)}
									onclick={() => controlOrca('start')}
								>
									{#if orcaActionPending === 'start'}
										<Spinner data-icon="inline-start" />
										{t('workspace.orca.starting')}
									{:else}
										<PlayIcon data-icon="inline-start" />
										{t('workspace.orca.startServiceBtn')}
									{/if}
								</Button>
							{:else if workspaceWebClientUrl}
								<Button
									size="sm"
									class="w-full sm:w-auto"
									href={workspaceWebClientUrl}
									target="_blank"
									rel="noopener noreferrer"
								>
									<ExternalLinkIcon data-icon="inline-start" />
									{t('workspace.orca.openWebClient')}
								</Button>
							{:else if orca.web_client_available === false}
								<Button
									size="sm"
									class="w-full sm:w-auto"
									onclick={() => cp.triggerInstall(isHeadless ? 'orca-headless' : 'orca-update')}
								>
									<ArrowUpCircleIcon data-icon="inline-start" />
									{t('workspace.orca.repairWebClientBtn')}
								</Button>
							{/if}
							{#if orca.has_update}
								<Button
									variant={!orca.active || workspaceWebClientUrl ? 'outline' : 'default'}
									size="sm"
									class="flex-1 sm:flex-initial"
									onclick={() => cp.triggerInstall('orca-update')}
								>
									<ArrowUpCircleIcon data-icon="inline-start" />
									{t('workspace.orca.updateBtn', { version: orca.latest_version ?? '' })}
								</Button>
							{/if}
							<Button variant="outline" size="sm" class="flex-1 sm:flex-initial" onclick={openPairModal}>
								<QrCodeIcon data-icon="inline-start" />
								{t('workspace.orca.infoPairingBtn')}
							</Button>
							<Button
								variant="outline"
								size="sm"
								class="flex-1 sm:flex-initial"
								onclick={() => (domainModalOpen = true)}
							>
								<GlobeIcon data-icon="inline-start" />
								{t('workspace.orca.domainBtn')}
							</Button>
							<Button
								variant="outline"
								size="sm"
								class="flex-1 sm:flex-initial"
								onclick={() => (commitAiModalOpen = true)}
							>
								<SparklesIcon data-icon="inline-start" />
								{t('workspace.orca.commitAiBtn')}
							</Button>
						</div>

						<DropdownMenu.Root>
							<DropdownMenu.Trigger>
								{#snippet child({ props })}
									<Button
										variant="outline"
										size="sm"
										class="w-full shrink-0 sm:ml-auto sm:w-auto"
										disabled={Boolean(orcaActionPending)}
										{...props}
									>
										{#if orcaActionPending === 'restart'}
											<Spinner data-icon="inline-start" />
											{t('workspace.orca.restarting')}
										{:else if orcaActionPending === 'stop'}
											<Spinner data-icon="inline-start" />
											{t('workspace.orca.stopping')}
										{:else}
											{t('workspace.orca.actionsBtn')}
											<ChevronDownIcon data-icon="inline-end" />
										{/if}
									</Button>
								{/snippet}
							</DropdownMenu.Trigger>
							<DropdownMenu.Content align="end" class="w-56">
								<DropdownMenu.Group>
									<DropdownMenu.Label class="text-xs text-muted-foreground">
										{t('workspace.orca.actionsMenuLabel')}
									</DropdownMenu.Label>
									<DropdownMenu.Separator />
									{#if orca.active}
										<DropdownMenu.Item
											disabled={Boolean(orcaActionPending)}
											onclick={() => controlOrca('restart')}
										>
											<RotateCwIcon />
											<span>{t('common.actions.restart')}</span>
										</DropdownMenu.Item>
										<DropdownMenu.Item
											disabled={Boolean(orcaActionPending)}
											onclick={() => controlOrca('stop')}
										>
											<SquareIcon />
											<span>{t('common.actions.stop')}</span>
										</DropdownMenu.Item>
										<DropdownMenu.Separator />
									{/if}
									<DropdownMenu.Item
										onclick={() =>
											cp.triggerInstall(isHeadless ? 'orca-switch-desktop' : 'orca-switch-headless')}
									>
										{#if isHeadless}
											<MonitorIcon />
											<span>{t('workspace.orca.switchToDesktop')}</span>
										{:else}
											<TerminalIcon />
											<span>{t('workspace.orca.switchToHeadless')}</span>
										{/if}
									</DropdownMenu.Item>
									<DropdownMenu.Separator />
									<DropdownMenu.Item
										variant="destructive"
										onclick={() => cp.triggerInstall('orca-uninstall')}
									>
										<Trash2Icon />
										<span>{t('common.actions.uninstall')}</span>
									</DropdownMenu.Item>
								</DropdownMenu.Group>
							</DropdownMenu.Content>
						</DropdownMenu.Root>
					{:else}
						<div class="flex w-full flex-wrap items-center gap-2 sm:w-auto">
							<Button size="sm" class="flex-1 sm:flex-initial" onclick={() => cp.triggerInstall('orca-headless')}>
								<TerminalIcon data-icon="inline-start" />
								{t('workspace.orca.setupHeadless')}
							</Button>
							<Button variant="outline" size="sm" class="flex-1 sm:flex-initial" onclick={() => cp.triggerInstall('orca-desktop')}>
								<MonitorIcon data-icon="inline-start" />
								{t('workspace.orca.setupDesktop')}
							</Button>
						</div>
					{/if}
				</Card.Footer>
			</Card.Root>

			<!-- Oh My Zsh & Terminal Shell Card -->
			<Card.Root class="flex flex-col justify-between">
				<Card.Header>
					<div class="flex flex-wrap items-start justify-between gap-2">
						<div>
							<Card.Title>{t('workspace.shell.title')}</Card.Title>
							<Card.Description>{t('workspace.shell.subtitle')}</Card.Description>
						</div>
						<StatusBadge
							tone={shell.oh_my_zsh ? 'success' : 'neutral'}
							label={shell.oh_my_zsh ? t('common.status.installed') : t('common.status.notInstalled')}
						/>
					</div>
				</Card.Header>

				<Card.Content class="flex flex-col gap-4">
					<p class="text-xs leading-relaxed text-muted-foreground">
						{t('workspace.shell.description')}
					</p>

					<div class="flex flex-col gap-2 rounded-md border bg-muted/40 p-3 text-xs">
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.shell.defaultUserShell')}</span>
							<span class="truncate font-mono font-semibold">{shell.current_shell || '/bin/bash'}</span>
						</div>
						<Separator />
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.shell.omzStatus')}</span>
							<span class="text-right">{shell.oh_my_zsh ? t('workspace.shell.omzActivePath') : t('common.status.notInstalled')}</span>
						</div>
						<Separator />
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.shell.activePromptTheme')}</span>
							<span class="truncate font-mono font-semibold text-primary">{shell.active_theme || '-'}</span>
						</div>
						<Separator />
						<div class="flex items-center justify-between gap-2">
							<span class="text-muted-foreground">{t('workspace.shell.nerdFont')}</span>
							<span class="truncate font-mono font-semibold">
								{shell.nerd_font || t('common.status.notInstalled')}
							</span>
						</div>
					</div>

					<Field.FieldGroup>
						<Field.Field>
							<Field.FieldTitle id="zsh-theme-label">{t('workspace.shell.changeThemeLabel')}</Field.FieldTitle>
							<ToggleGroup.Root
								type="single"
								value={selectedThemeKey}
								variant="outline"
								spacing={2}
								class="flex w-full flex-wrap"
								aria-labelledby="zsh-theme-label"
								onValueChange={(val) => {
									if (val) cp.triggerInstall(val);
								}}
							>
								<ToggleGroup.Item value="zsh-p10k" class="min-w-[7rem] flex-1">Powerlevel10k</ToggleGroup.Item>
								<ToggleGroup.Item value="zsh-agnoster" class="min-w-[6rem] flex-1">Agnoster</ToggleGroup.Item>
								<ToggleGroup.Item value="zsh-robbyrussell" class="min-w-[7rem] flex-1">Robbyrussell</ToggleGroup.Item>
							</ToggleGroup.Root>
						</Field.Field>
					</Field.FieldGroup>
				</Card.Content>

				<Card.Footer>
					<Button
						variant={shell.oh_my_zsh ? 'outline' : 'default'}
						size="sm"
						class="w-full sm:w-auto"
						onclick={() => cp.triggerInstall('zsh')}
					>
						<TerminalIcon data-icon="inline-start" />
						{shell.oh_my_zsh ? t('workspace.shell.reinstallOmz') : t('workspace.shell.installOmz')}
					</Button>
				</Card.Footer>
			</Card.Root>
		</div>
	{/if}
</div>

<OrcaPairingModal
	bind:open={pairModalOpen}
	bind:workspace
	onCopy={copyText}
	onOpenDomain={() => (domainModalOpen = true)}
/>

<OrcaDomainModal
	bind:open={domainModalOpen}
	onChanged={() => loadWorkspace(false)}
	onOpenPairing={() => (pairModalOpen = true)}
/>

<OrcaCommitAiModal bind:open={commitAiModalOpen} onSaved={() => loadWorkspace(false)} />
