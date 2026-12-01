<script lang="ts">
	import { onMount } from 'svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as Collapsible from '#lib/components/ui/collapsible/index.js';
	import * as Dialog from '#lib/components/ui/dialog/index.js';
	import * as NativeSelect from '#lib/components/ui/native-select/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import { Spinner } from '#lib/components/ui/spinner/index.js';
	import ResponsiveTableWrapper from '#lib/components/shared/ResponsiveTableWrapper.svelte';
	import StatusBadge from '#lib/components/shared/StatusBadge.svelte';
	import { api } from '#lib/api/client.js';
	import { t } from '#lib/i18n/index.svelte.js';
	import { cp } from '#lib/stores/control-plane.svelte.js';
	import type { AVDStatusReport, AVDSystemImage } from '#lib/types/api.js';
	import { toast } from 'svelte-sonner';
	import AlertTriangleIcon from '@lucide/svelte/icons/alert-triangle';
	import CheckCircle2Icon from '@lucide/svelte/icons/check-circle-2';
	import ChevronDownIcon from '@lucide/svelte/icons/chevron-down';
	import CpuIcon from '@lucide/svelte/icons/cpu';
	import DownloadIcon from '@lucide/svelte/icons/download';
	import FolderIcon from '@lucide/svelte/icons/folder';
	import HardDriveIcon from '@lucide/svelte/icons/hard-drive';
	import PlayIcon from '@lucide/svelte/icons/play';
	import PlusIcon from '@lucide/svelte/icons/plus';
	import RefreshCwIcon from '@lucide/svelte/icons/refresh-cw';
	import SmartphoneIcon from '@lucide/svelte/icons/smartphone';
	import SquareIcon from '@lucide/svelte/icons/square';
	import TerminalIcon from '@lucide/svelte/icons/terminal';
	import Trash2Icon from '@lucide/svelte/icons/trash-2';

	let report = $state<AVDStatusReport | null>(null);
	let loading = $state(true);
	let refreshing = $state(false);
	let fetchingCatalog = $state(false);
	let catalogOpen = $state(false);
	let installApiLevel = $state('35');
	let installTag = $state('google_apis_playstore');

	let createOpen = $state(false);
	let creating = $state(false);
	let formName = $state('');
	let formSystemImage = $state('');
	let formDevice = $state('pixel_4');
	let formRamMB = $state('1536');
	let formSdcard = $state('512M');
	let formForce = $state(false);

	let busyAVD = $state<string>('');

	const installedImages = $derived<AVDSystemImage[]>(
		(report?.available_system_images ?? report?.system_images ?? []).filter((i) => i.installed)
	);

	const notInstalledImages = $derived<AVDSystemImage[]>(
		(report?.available_system_images ?? []).filter((i) => !i.installed)
	);

	const selectedImageObj = $derived<AVDSystemImage | undefined>(
		(report?.available_system_images ?? report?.system_images ?? []).find(
			(i) => i.package === formSystemImage
		)
	);

	async function loadStatus(isRefresh = false, refreshCatalog = false) {
		if (refreshCatalog) fetchingCatalog = true;
		else if (isRefresh) refreshing = true;
		else if (!report) loading = true;

		try {
			const res = await api.getAVDStatus(refreshCatalog);
			report = {
				...res,
				system_images: Array.isArray(res?.system_images) ? res.system_images : [],
				available_system_images: Array.isArray(res?.available_system_images)
					? res.available_system_images
					: [],
				device_profiles: Array.isArray(res?.device_profiles) ? res.device_profiles : [],
				avds: Array.isArray(res?.avds) ? res.avds : []
			};
			if (!formSystemImage) {
				const firstInstalled = report.system_images[0]?.package;
				const firstCatalog = report.available_system_images[0]?.package;
				formSystemImage = firstInstalled || firstCatalog || '';
			}
			if (refreshCatalog) catalogOpen = true;
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('avd.loadFailed'));
		} finally {
			loading = false;
			refreshing = false;
			fetchingCatalog = false;
		}
	}

	function openCreateModal(preferredPkg = '') {
		formName = '';
		formSystemImage =
			preferredPkg ||
			report?.system_images?.[0]?.package ||
			report?.available_system_images?.[0]?.package ||
			'';
		formDevice = report?.device_profiles?.[0]?.id ?? 'pixel_4';
		formRamMB = '1536';
		formSdcard = '512M';
		formForce = false;
		createOpen = true;
	}

	async function handleCreateAVD(e: SubmitEvent) {
		e.preventDefault();
		if (!formName.trim() || !formSystemImage || !selectedImageObj?.installed) return;
		creating = true;
		try {
			await api.createAVD({
				name: formName.trim(),
				system_image: formSystemImage,
				device: formDevice,
				ram_mb: Number(formRamMB) || 1536,
				sdcard: formSdcard.trim() || '512M',
				force: formForce
			});
			toast.success(t('avd.createdToast', { name: formName.trim() }));
			createOpen = false;
			await loadStatus(true);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to create AVD');
		} finally {
			creating = false;
		}
	}

	async function handleStart(name: string, headless: boolean) {
		busyAVD = name;
		try {
			await api.startAVD(name, headless);
			toast.success(t('avd.startedToast', { name }));
			await loadStatus(true);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to start AVD');
		} finally {
			busyAVD = '';
		}
	}

	async function handleStop(name: string) {
		busyAVD = name;
		try {
			await api.stopAVD(name);
			toast.success(t('avd.stoppedToast', { name }));
			await loadStatus(true);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to stop AVD');
		} finally {
			busyAVD = '';
		}
	}

	async function handleDelete(name: string) {
		const ok = await cp.confirm({
			title: t('avd.deleteConfirmTitle'),
			description: t('avd.deleteConfirmDesc', { name }),
			confirmText: t('avd.deleteBtn'),
			destructive: true
		});
		if (!ok) return;

		busyAVD = name;
		try {
			await api.deleteAVD(name);
			toast.success(t('avd.deletedToast', { name }));
			await loadStatus(true);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Failed to delete AVD');
		} finally {
			busyAVD = '';
		}
	}

	onMount(() => loadStatus(false));

	$effect(() => {
		if (cp.refreshTick > 0) loadStatus(false);
	});
</script>

<div class="min-w-0 space-y-4 sm:space-y-6">
	<!-- Page Header -->
	<div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
		<div class="min-w-0 space-y-1">
			<h1 class="text-xl font-bold tracking-tight sm:text-2xl">{t('avd.title')}</h1>
			<p class="text-sm text-muted-foreground">{t('avd.subtitle')}</p>
		</div>
		<div class="grid grid-cols-2 gap-2 sm:flex sm:shrink-0 sm:items-center">
			<Button variant="outline" size="sm" disabled={refreshing} onclick={() => loadStatus(true)}>
				{#if refreshing}
					<Spinner data-icon="inline-start" />
				{:else}
					<RefreshCwIcon data-icon="inline-start" />
				{/if}
				{t('avd.refreshBtn')}
			</Button>
			<Button
				size="sm"
				disabled={!report?.avdmanager_installed}
				onclick={() => openCreateModal()}
			>
				<PlusIcon data-icon="inline-start" />
				{t('avd.createBtn')}
			</Button>
		</div>
	</div>

	{#if loading}
		<div class="grid grid-cols-1 gap-3 sm:grid-cols-2 sm:gap-4 lg:grid-cols-4">
			{#each [1, 2, 3, 4] as idx (idx)}
				<Card.Root>
					<Card.Header>
						<Skeleton class="h-4 w-28" />
						<Skeleton class="h-6 w-36" />
					</Card.Header>
				</Card.Root>
			{/each}
		</div>
	{:else if report}
		{#if !report.sdkmanager_installed || !report.emulator_installed || (report.system_images ?? []).length === 0}
			<Alert.Root>
				<AlertTriangleIcon />
				<Alert.Description>{t('avd.missingToolsWarning')}</Alert.Description>
			</Alert.Root>
		{/if}

		<!-- Summary Cards -->
		<div class="grid grid-cols-1 gap-3 sm:grid-cols-2 sm:gap-4 lg:grid-cols-4">
			<Card.Root class="gap-1.5 py-3.5 sm:py-4">
				<Card.Header class="px-4 py-0">
					<Card.Description class="flex items-center gap-1.5 text-xs">
						<FolderIcon class="size-3.5 shrink-0" />
						<span class="truncate">{t('avd.sdkDirLabel')}</span>
					</Card.Description>
					<Card.Title class="truncate font-mono text-sm" title={report.sdk_dir}>
						{report.sdk_dir}
					</Card.Title>
				</Card.Header>
			</Card.Root>

			<Card.Root class="gap-1.5 py-3.5 sm:py-4">
				<Card.Header class="px-4 py-0">
					<Card.Description class="flex items-center gap-1.5 text-xs">
						<SmartphoneIcon class="size-3.5 shrink-0" />
						<span class="truncate">{t('avd.emulatorLabel')}</span>
					</Card.Description>
					<div class="flex items-center justify-between gap-2">
						<Card.Title class="truncate font-mono text-sm">
							{report.emulator_installed
								? `v${report.emulator_version || t('avd.ready')}`
								: t('avd.missing')}
						</Card.Title>
						<StatusBadge
							tone={report.emulator_installed ? 'success' : 'neutral'}
							label={report.emulator_installed ? t('avd.ready') : t('avd.missing')}
						/>
					</div>
				</Card.Header>
			</Card.Root>

			<Card.Root class="gap-1.5 py-3.5 sm:py-4">
				<Card.Header class="px-4 py-0">
					<Card.Description class="flex items-center gap-1.5 text-xs">
						<CpuIcon class="size-3.5 shrink-0" />
						<span class="truncate">{t('avd.kvmLabel')}</span>
					</Card.Description>
					<div class="flex items-center justify-between gap-2">
						<Card.Title class="truncate text-sm">
							{report.kvm_available ? t('avd.kvmReady') : t('avd.kvmMissing')}
						</Card.Title>
						<StatusBadge
							tone={report.kvm_available ? 'success' : 'warning'}
							label={report.kvm_available ? 'KVM' : 'SW'}
						/>
					</div>
				</Card.Header>
			</Card.Root>

			<Card.Root class="gap-1.5 py-3.5 sm:py-4">
				<Card.Header class="px-4 py-0">
					<Card.Description class="flex items-center gap-1.5 text-xs">
						<HardDriveIcon class="size-3.5 shrink-0" />
						<span class="truncate">{t('avd.avdHomeLabel')}</span>
					</Card.Description>
					<Card.Title class="truncate font-mono text-xs" title={report.avd_home}>
						{report.avd_home}
					</Card.Title>
				</Card.Header>
			</Card.Root>
		</div>

		<!-- System Images Management -->
		<Card.Root>
			<Card.Header class="flex flex-col gap-3 pb-3 sm:flex-row sm:items-center sm:justify-between">
				<div class="min-w-0 space-y-1">
					<div class="flex flex-wrap items-center gap-2">
						<Card.Title class="text-base">{t('avd.systemImagesTitle')}</Card.Title>
						<Badge variant="secondary" class="text-[11px] tabular-nums">
							{t('avd.installedCountLabel', { count: installedImages.length })}
						</Badge>
					</div>
					<Card.Description>{t('avd.systemImagesDesc')}</Card.Description>
				</div>
				<Button
					variant="outline"
					size="sm"
					class="w-full sm:w-auto sm:shrink-0"
					disabled={fetchingCatalog || !report.sdkmanager_installed}
					onclick={() => loadStatus(true, true)}
				>
					{#if fetchingCatalog}
						<Spinner data-icon="inline-start" />
					{:else}
						<RefreshCwIcon data-icon="inline-start" />
					{/if}
					{t('avd.refreshCatalogBtn')}
				</Button>
			</Card.Header>

			<Card.Content class="space-y-4">
				<!-- Quick Install Bar -->
				<div class="flex flex-col gap-2.5 rounded-lg border bg-muted/30 p-3 lg:flex-row lg:items-end">
					<div class="grid flex-1 grid-cols-1 gap-2.5 sm:grid-cols-2">
						<div class="min-w-0 space-y-1">
							<Label for="install-api" class="text-xs text-muted-foreground">
								{t('avd.installApiLabel')}
							</Label>
							<NativeSelect.Root
								id="install-api"
								size="sm"
								class="w-full"
								bind:value={installApiLevel}
							>
								<NativeSelect.Option value="37.0">Android 17 (API 37.0)</NativeSelect.Option>
								<NativeSelect.Option value="36">Android 16 (API 36)</NativeSelect.Option>
								<NativeSelect.Option value="35">Android 15 (API 35)</NativeSelect.Option>
								<NativeSelect.Option value="34">Android 14 (API 34)</NativeSelect.Option>
								<NativeSelect.Option value="33">Android 13 (API 33)</NativeSelect.Option>
							</NativeSelect.Root>
						</div>

						<div class="min-w-0 space-y-1">
							<Label for="install-tag" class="text-xs text-muted-foreground">
								{t('avd.installVariantLabel')}
							</Label>
							<NativeSelect.Root
								id="install-tag"
								size="sm"
								class="w-full"
								bind:value={installTag}
							>
								<NativeSelect.Option value="google_apis_playstore">Google Play Store</NativeSelect.Option>
								<NativeSelect.Option value="google_apis">Google APIs</NativeSelect.Option>
								<NativeSelect.Option value="default">AOSP Default (No Google Apps)</NativeSelect.Option>
								<NativeSelect.Option value="google_atd">Google ATD (Ringan)</NativeSelect.Option>
								<NativeSelect.Option value="google_apis_playstore_ps16k">Play Store (16KB Page)</NativeSelect.Option>
							</NativeSelect.Root>
						</div>
					</div>

					<Button
						size="sm"
						class="w-full shrink-0 lg:w-auto"
						onclick={() => cp.triggerInstall('android-avd', `${installApiLevel};${installTag}`)}
					>
						<DownloadIcon data-icon="inline-start" />
						{t('avd.installBtn')}
					</Button>
				</div>

				<!-- Installed Images List -->
				{#if installedImages.length > 0}
					<div class="grid grid-cols-1 gap-2.5 md:grid-cols-2">
						{#each installedImages as img (img.package)}
							<div class="flex items-center justify-between gap-2 rounded-lg border bg-card px-3 py-2.5">
								<div class="flex min-w-0 items-center gap-2.5">
									<CheckCircle2Icon class="size-4 shrink-0 text-emerald-500" />
									<div class="min-w-0">
										<p class="truncate text-xs font-medium text-foreground sm:text-sm">
											{img.display_name}
										</p>
										<p class="truncate font-mono text-[11px] text-muted-foreground">
											{img.package}
										</p>
									</div>
								</div>
								<Button
									variant="outline"
									size="xs"
									class="shrink-0"
									disabled={!report.avdmanager_installed}
									onclick={() => openCreateModal(img.package)}
								>
									<PlusIcon data-icon="inline-start" />
									{t('avd.createBtn')}
								</Button>
							</div>
						{/each}
					</div>
				{:else}
					<p class="text-sm text-muted-foreground">{t('avd.noSystemImages')}</p>
				{/if}

				<!-- Collapsible Available Catalog -->
				{#if notInstalledImages.length > 0}
					<Collapsible.Root bind:open={catalogOpen} class="border-t pt-3">
						<Collapsible.Trigger
							class="flex w-full items-center justify-between rounded-md px-1 py-1 text-left text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
						>
							<span>
								{catalogOpen
									? t('avd.catalogToggleHide')
									: t('avd.catalogToggleShow', { count: notInstalledImages.length })}
							</span>
							<ChevronDownIcon
								class="size-4 transition-transform duration-150 {catalogOpen ? 'rotate-180' : ''}"
							/>
						</Collapsible.Trigger>
						<Collapsible.Content class="pt-3">
							<div class="grid grid-cols-1 gap-2 sm:grid-cols-2 xl:grid-cols-3">
								{#each notInstalledImages.slice(0, 15) as img (img.package)}
									<div class="flex items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2">
										<div class="min-w-0">
											<p class="truncate text-xs font-medium text-foreground" title={img.display_name}>
												{img.display_name}
											</p>
											<p class="truncate font-mono text-[11px] text-muted-foreground" title={img.package}>
												{img.package}
											</p>
										</div>
										<Button
											variant="outline"
											size="xs"
											class="shrink-0"
											onclick={() => cp.triggerInstall('android-avd', img.package)}
										>
											<DownloadIcon class="size-3.5" />
										</Button>
									</div>
								{/each}
							</div>
						</Collapsible.Content>
					</Collapsible.Root>
				{/if}
			</Card.Content>
		</Card.Root>

		<!-- AVD List -->
		<Card.Root>
			<Card.Header class="pb-3">
				<Card.Title class="text-base">{t('avd.avdListTitle')}</Card.Title>
				<Card.Description>{t('avd.avdListDesc')}</Card.Description>
			</Card.Header>
			<Card.Content class="p-0">
				{#if (report.avds ?? []).length === 0}
					<div class="flex flex-col items-center justify-center gap-2 border-t px-4 py-10 text-center">
						<SmartphoneIcon class="size-8 text-muted-foreground/60" />
						<p class="text-sm font-medium">{t('avd.noAvdsTitle')}</p>
						<p class="max-w-md text-xs text-muted-foreground">{t('avd.noAvdsDesc')}</p>
					</div>
				{:else}
					<!-- Mobile Cards (< 640px) -->
					<div class="flex flex-col gap-3 border-t p-3 sm:hidden">
						{#each report.avds as avd (avd.name)}
							{@const isBusy = busyAVD === avd.name}
							<div class="space-y-3 rounded-lg border bg-background p-3.5">
								<div class="flex items-start justify-between gap-2">
									<div class="min-w-0">
										<p class="truncate font-mono text-sm font-semibold text-foreground">{avd.name}</p>
										<p class="truncate text-xs text-muted-foreground">{avd.device || '-'}</p>
									</div>
									{#if avd.running}
										<StatusBadge
											tone="success"
											label={t('avd.runningStatus', { serial: avd.adb_serial || 'adb' })}
										/>
									{:else}
										<StatusBadge tone="neutral" label={t('avd.stoppedStatus')} />
									{/if}
								</div>

								<div class="grid grid-cols-2 gap-2 rounded-md border bg-muted/30 px-2.5 py-2 text-xs">
									<div class="min-w-0">
										<span class="block text-[11px] text-muted-foreground">{t('avd.colTarget')}</span>
										<span class="block truncate font-mono font-medium">
											API {avd.api_level || '-'} • {avd.tag || avd.abi || '-'}
										</span>
									</div>
									<div class="min-w-0">
										<span class="block text-[11px] text-muted-foreground">{t('avd.colRam')}</span>
										<span class="block truncate font-mono font-medium">
											{avd.ram_mb ? `${avd.ram_mb} MB` : '-'}
										</span>
									</div>
								</div>

								<div class="flex flex-wrap items-center gap-2">
									{#if avd.running}
										<Button
											variant="outline"
											size="sm"
											class="flex-1"
											disabled={isBusy}
											onclick={() => handleStop(avd.name)}
										>
											<SquareIcon data-icon="inline-start" />
											{t('avd.stopBtn')}
										</Button>
									{:else}
										<Button
											size="sm"
											class="flex-1"
											disabled={isBusy || !report.emulator_installed}
											onclick={() => handleStart(avd.name, false)}
										>
											<PlayIcon data-icon="inline-start" />
											{t('avd.startGuiBtn')}
										</Button>
										<Button
											variant="outline"
											size="sm"
											class="flex-1"
											disabled={isBusy || !report.emulator_installed}
											onclick={() => handleStart(avd.name, true)}
										>
											<TerminalIcon data-icon="inline-start" />
											{t('avd.startHeadlessBtn')}
										</Button>
									{/if}
									<Button
										variant="ghost"
										size="sm"
										disabled={isBusy}
										aria-label={t('avd.deleteBtn')}
										class="text-destructive hover:text-destructive"
										onclick={() => handleDelete(avd.name)}
									>
										<Trash2Icon class="size-4" />
									</Button>
								</div>
							</div>
						{/each}
					</div>

					<!-- Desktop Table (>= 640px) -->
					<div class="hidden sm:block">
						<ResponsiveTableWrapper label={t('avd.avdListTitle')} stackOnMobile={false}>
							<Table.Root>
								<Table.Header>
									<Table.Row>
										<Table.Head>{t('avd.colName')}</Table.Head>
										<Table.Head>{t('avd.colDevice')}</Table.Head>
										<Table.Head>{t('avd.colTarget')}</Table.Head>
										<Table.Head>{t('avd.colRam')}</Table.Head>
										<Table.Head>{t('avd.colStatus')}</Table.Head>
										<Table.Head class="text-right">{t('avd.colActions')}</Table.Head>
									</Table.Row>
								</Table.Header>
								<Table.Body>
									{#each report.avds as avd (avd.name)}
										{@const isBusy = busyAVD === avd.name}
										<Table.Row>
											<Table.Cell class="font-mono font-semibold">{avd.name}</Table.Cell>
											<Table.Cell class="text-muted-foreground">{avd.device || '-'}</Table.Cell>
											<Table.Cell>
												<span class="font-mono text-xs">
													API {avd.api_level || '-'} • {avd.tag || avd.abi || '-'}
												</span>
											</Table.Cell>
											<Table.Cell class="font-mono text-xs">
												{avd.ram_mb ? `${avd.ram_mb} MB` : '-'}
											</Table.Cell>
											<Table.Cell>
												{#if avd.running}
													<StatusBadge
														tone="success"
														label={t('avd.runningStatus', { serial: avd.adb_serial || 'adb' })}
													/>
												{:else}
													<StatusBadge tone="neutral" label={t('avd.stoppedStatus')} />
												{/if}
											</Table.Cell>
											<Table.Cell class="text-right">
												<div class="flex flex-wrap items-center justify-end gap-1.5">
													{#if avd.running}
														<Button
															variant="outline"
															size="xs"
															disabled={isBusy}
															onclick={() => handleStop(avd.name)}
														>
															<SquareIcon data-icon="inline-start" />
															{t('avd.stopBtn')}
														</Button>
													{:else}
														<Button
															size="xs"
															disabled={isBusy || !report.emulator_installed}
															onclick={() => handleStart(avd.name, false)}
														>
															<PlayIcon data-icon="inline-start" />
															{t('avd.startGuiBtn')}
														</Button>
														<Button
															variant="outline"
															size="xs"
															disabled={isBusy || !report.emulator_installed}
															onclick={() => handleStart(avd.name, true)}
														>
															<TerminalIcon data-icon="inline-start" />
															{t('avd.startHeadlessBtn')}
														</Button>
													{/if}
													<Button
														variant="ghost"
														size="xs"
														disabled={isBusy}
														class="text-destructive hover:text-destructive"
														onclick={() => handleDelete(avd.name)}
													>
														<Trash2Icon data-icon="inline-start" />
														{t('avd.deleteBtn')}
													</Button>
												</div>
											</Table.Cell>
										</Table.Row>
									{/each}
								</Table.Body>
							</Table.Root>
						</ResponsiveTableWrapper>
					</div>
				{/if}
			</Card.Content>
		</Card.Root>
	{/if}
</div>

<Dialog.Root bind:open={createOpen}>
	<Dialog.Content class="max-h-[90dvh] overflow-y-auto sm:max-w-lg">
		<Dialog.Header>
			<Dialog.Title>{t('avd.createModalTitle')}</Dialog.Title>
			<Dialog.Description>{t('avd.createModalDesc')}</Dialog.Description>
		</Dialog.Header>

		<form class="flex flex-col gap-4" onsubmit={handleCreateAVD}>
			<div class="flex flex-col gap-1.5">
				<Label for="avd-name">{t('avd.fieldName')}</Label>
				<Input
					id="avd-name"
					placeholder={t('avd.fieldNamePlaceholder')}
					bind:value={formName}
					required
				/>
			</div>

			<div class="flex flex-col gap-1.5">
				<Label for="avd-image">{t('avd.fieldSystemImage')}</Label>
				<NativeSelect.Root id="avd-image" class="w-full min-w-0" bind:value={formSystemImage}>
					{#if installedImages.length > 0}
						<optgroup label={t('avd.installedImagesGroup')}>
							{#each installedImages as img (img.package)}
								<NativeSelect.Option value={img.package}>
									✓ {img.display_name}
								</NativeSelect.Option>
							{/each}
						</optgroup>
					{/if}
					{#if notInstalledImages.length > 0}
						<optgroup label={t('avd.availableImagesGroup')}>
							{#each notInstalledImages as img (img.package)}
								<NativeSelect.Option value={img.package}>
									↓ {img.display_name}
								</NativeSelect.Option>
							{/each}
						</optgroup>
					{/if}
				</NativeSelect.Root>

				{#if formSystemImage && !selectedImageObj?.installed}
					<div class="flex flex-col gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-2.5 text-xs">
						<p class="text-muted-foreground">{t('avd.selectedNotInstalledHint')}</p>
						<Button
							type="button"
							variant="outline"
							size="xs"
							class="w-fit"
							onclick={() => {
								createOpen = false;
								cp.triggerInstall('android-avd', formSystemImage);
							}}
						>
							<DownloadIcon data-icon="inline-start" />
							{t('avd.installSelectedImageBtn')}
						</Button>
					</div>
				{/if}
			</div>

			<div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
				<div class="flex min-w-0 flex-col gap-1.5">
					<Label for="avd-device">{t('avd.fieldDevice')}</Label>
					<NativeSelect.Root id="avd-device" class="w-full min-w-0" bind:value={formDevice}>
						{#each report?.device_profiles ?? [] as dev (dev.id)}
							<NativeSelect.Option value={dev.id}>{dev.name}</NativeSelect.Option>
						{/each}
					</NativeSelect.Root>
				</div>

				<div class="flex min-w-0 flex-col gap-1.5">
					<Label for="avd-ram">{t('avd.fieldRam')}</Label>
					<NativeSelect.Root id="avd-ram" class="w-full min-w-0" bind:value={formRamMB}>
						<NativeSelect.Option value="1024">1024 MB</NativeSelect.Option>
						<NativeSelect.Option value="1536">1536 MB</NativeSelect.Option>
						<NativeSelect.Option value="2048">2048 MB</NativeSelect.Option>
						<NativeSelect.Option value="3072">3072 MB</NativeSelect.Option>
						<NativeSelect.Option value="4096">4096 MB</NativeSelect.Option>
					</NativeSelect.Root>
				</div>
			</div>
			<p class="text-xs text-muted-foreground">{t('avd.ramHint')}</p>

			<div class="flex flex-col gap-1.5">
				<Label for="avd-sdcard">{t('avd.fieldSdcard')}</Label>
				<Input id="avd-sdcard" bind:value={formSdcard} />
			</div>

			<label class="flex items-center gap-2 text-xs select-none">
				<input type="checkbox" bind:checked={formForce} class="accent-primary" />
				<span>{t('avd.fieldForce')}</span>
			</label>

			<Dialog.Footer class="flex-col-reverse gap-2 sm:flex-row">
				<Button type="button" variant="outline" onclick={() => (createOpen = false)}>
					{t('common.actions.cancel')}
				</Button>
				<Button
					type="submit"
					disabled={creating || !formName.trim() || !formSystemImage || !selectedImageObj?.installed}
				>
					{#if creating}
						<Spinner data-icon="inline-start" />
						{t('avd.creatingBtn')}
					{:else}
						{t('avd.createSubmitBtn')}
					{/if}
				</Button>
			</Dialog.Footer>
		</form>
	</Dialog.Content>
</Dialog.Root>
