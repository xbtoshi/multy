"use client";

import * as React from "react";

import {
  ActivityIcon,
  BoxesIcon,
  CpuIcon,
  RefreshCwIcon,
  ServerIcon,
  ShieldCheckIcon,
  SmartphoneIcon,
  WifiIcon,
  WifiOffIcon,
} from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import { setVisibleInterval } from "@/lib/polling";
import type { MultyResource } from "@/lib/types";
import { cn } from "@/lib/utils";

interface MultyStatus {
  runner: {
    socket: string;
    connected: boolean;
    version?: string;
    platform?: string;
    drivers?: string[];
    error?: string;
  };
  gateway: { limit: number; in_flight: number; peak: number };
  orchestrator: { enabled: boolean };
}

function StatRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-4 py-1.5 text-sm">
      <span className="text-muted-foreground">{label}</span>
      <span className="font-medium">{children}</span>
    </div>
  );
}

function Dot({ ok }: { ok: boolean }) {
  return <span className={cn("inline-block size-2 shrink-0 rounded-full", ok ? "bg-emerald-500" : "bg-red-500")} />;
}

export default function RuntimePage() {
  const [status, setStatus] = React.useState<MultyStatus | null>(null);
  const [resources, setResources] = React.useState<MultyResource[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [refreshing, setRefreshing] = React.useState(false);

  const load = React.useCallback(async () => {
    setRefreshing(true);
    try {
      const st = await api.multyStatus();
      setStatus(st);
      setError(null);
      if (st.runner.connected) {
        const res = await api.multyResources();
        setResources(res.resources ?? []);
      } else {
        setResources([]);
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshing(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
    return setVisibleInterval(load, 5000);
  }, [load]);

  const connected = status?.runner.connected ?? false;

  return (
    <div className="flex flex-col gap-4 p-4 md:p-6">
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-lg font-semibold">{t("Local runtime")}</h1>
          <p className="text-sm text-muted-foreground">
            {t("Runner, gateway slots, and orchestrator state for local targets.")}
          </p>
        </div>
        <Button variant="outline" size="sm" onClick={() => void load()} disabled={refreshing}>
          <RefreshCwIcon className={cn("size-4", refreshing && "animate-spin")} />
          {t("Refresh")}
        </Button>
      </div>

      {error && (
        <Card className="border-destructive/40">
          <CardContent className="py-3 text-sm text-destructive">{error}</CardContent>
        </Card>
      )}

      <div className="grid gap-4 md:grid-cols-3">
        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <ServerIcon className="size-4 text-muted-foreground" />
              {t("Runner")}
            </CardTitle>
            <CardDescription>{t("Local Rust process for devices and workspaces")}</CardDescription>
          </CardHeader>
          <CardContent>
            {!status ? (
              <Skeleton className="h-20 w-full" />
            ) : (
              <div className="divide-y">
                <StatRow label={t("Status")}>
                  <span className="flex items-center gap-2">
                    <Dot ok={connected} />
                    {connected ? t("Connected") : t("Offline")}
                  </span>
                </StatRow>
                <StatRow label={t("Platform")}>{status.runner.platform ?? "—"}</StatRow>
                <StatRow label={t("Version")}>{status.runner.version ?? "—"}</StatRow>
                <StatRow label={t("Socket")}>
                  <span className="max-w-[180px] truncate font-mono text-xs">{status.runner.socket}</span>
                </StatRow>
                {!connected && status.runner.error && (
                  <p className="pt-2 text-xs text-muted-foreground">{status.runner.error}</p>
                )}
              </div>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <CpuIcon className="size-4 text-muted-foreground" />
              {t("LLM gateway")}
            </CardTitle>
            <CardDescription>{t("In-flight slots on the shared local gateway")}</CardDescription>
          </CardHeader>
          <CardContent>
            {!status ? (
              <Skeleton className="h-20 w-full" />
            ) : (
              <div className="divide-y">
                <StatRow label={t("Slot limit")}>
                  {status.gateway.limit === 0 ? t("Unlimited") : status.gateway.limit}
                </StatRow>
                <StatRow label={t("In flight")}>{status.gateway.in_flight}</StatRow>
                <StatRow label={t("Peak")}>{status.gateway.peak}</StatRow>
                <StatRow label={t("Orchestrator")}>
                  <Badge variant={status.orchestrator.enabled ? "default" : "secondary"}>
                    {status.orchestrator.enabled ? t("Enabled") : t("Disabled")}
                  </Badge>
                </StatRow>
              </div>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <BoxesIcon className="size-4 text-muted-foreground" />
              {t("Drivers")}
            </CardTitle>
            <CardDescription>{t("Capabilities this runner exposes")}</CardDescription>
          </CardHeader>
          <CardContent>
            {!status ? (
              <Skeleton className="h-20 w-full" />
            ) : status.runner.drivers && status.runner.drivers.length > 0 ? (
              <div className="flex flex-wrap gap-2">
                {status.runner.drivers.map((d) => (
                  <Badge key={d} variant="secondary" className="gap-1">
                    <ShieldCheckIcon className="size-3" />
                    {d}
                  </Badge>
                ))}
              </div>
            ) : (
              <p className="text-sm text-muted-foreground">{t("No drivers reported.")}</p>
            )}
          </CardContent>
        </Card>
      </div>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="flex items-center gap-2 text-sm">
            <ActivityIcon className="size-4 text-muted-foreground" />
            {t("Resources")}
          </CardTitle>
          <CardDescription>{t("Targets visible to the runner")}</CardDescription>
        </CardHeader>
        <CardContent>
          {!status || resources === null ? (
            <Skeleton className="h-16 w-full" />
          ) : resources.length === 0 ? (
            <div className="flex items-center gap-2 py-4 text-sm text-muted-foreground">
              {connected ? <WifiIcon className="size-4" /> : <WifiOffIcon className="size-4" />}
              {connected ? t("No resources reported.") : t("Runner offline — start it with `multy-runner runner`.")}
            </div>
          ) : (
            <div className="divide-y">
              {resources.map((r) => (
                <div key={`${r.kind}/${r.id}`} className="flex items-center justify-between gap-4 py-2.5">
                  <div className="flex min-w-0 items-center gap-2.5">
                    <SmartphoneIcon className="size-4 shrink-0 text-muted-foreground" />
                    <div className="min-w-0">
                      <div className="truncate text-sm font-medium">{r.metadata?.name ?? r.id}</div>
                      <div className="truncate font-mono text-xs text-muted-foreground">{r.id}</div>
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Badge variant="outline">{r.kind}</Badge>
                    {r.metadata?.host && <span className="text-xs text-muted-foreground">{r.metadata.host}</span>}
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
