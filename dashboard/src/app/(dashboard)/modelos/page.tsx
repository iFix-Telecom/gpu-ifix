/**
 * /modelos — model aliases + upstreams control page (quick 260830-o2j).
 *
 * An RSC: reads the viewer role (`getViewerRole`) and the alias + upstream
 * lists server-side (`fetchModelAliasesServer` / `fetchUpstreamsServer` →
 * gateway admin API, key stays server-only) and hands them to the client
 * island. Owner: create/edit/delete alias rows (target, fallback models and
 * OpenRouter provider prefs), reorder them and toggle upstream `enabled`.
 * Anyone else reads only, and is told so by the "somente leitura" badge. The
 * gate here is COSMETIC — the server actions re-check requireOwner.
 */
import { LoadError } from "@/components/load-error";
import { Badge } from "@/components/ui/badge";
import { getViewerRole } from "@/lib/viewer";
import {
  fetchModelAliasesServer,
  fetchUpstreamsServer,
} from "@/lib/gateway-server";
import type { ModelAliasRow, UpstreamRow } from "@/lib/gateway";
import { ModelosControls } from "./modelos-controls";

export const dynamic = "force-dynamic";

export default async function ModelosPage() {
  const viewerRole = await getViewerRole();
  const isOwner = viewerRole === "owner";

  let aliases: ModelAliasRow[] = [];
  let upstreams: UpstreamRow[] = [];
  // A failure is tracked apart from its message: an error without a message
  // is still a failed load, and must not render the tables as if empty.
  let failed = false;
  let loadError: string | null = null;
  try {
    [aliases, upstreams] = await Promise.all([
      fetchModelAliasesServer(),
      fetchUpstreamsServer(),
    ]);
  } catch (e) {
    failed = true;
    loadError = (e as Error)?.message ?? null;
  }

  return (
    <div className="flex flex-col gap-8">
      <div className="flex flex-col gap-1">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-[28px] font-semibold leading-[1.2]">
            Modelos &amp; upstreams
          </h1>
          {!isOwner && <Badge variant="outline">somente leitura</Badge>}
        </div>
        <p className="text-[12px] font-semibold text-muted-foreground">
          Define para qual upstream e modelo vai cada nome de modelo pedido ao
          gateway, em que ordem, e quais upstreams ficam ligados.
        </p>
      </div>

      {failed ? (
        <LoadError
          title="Não foi possível carregar modelos e upstreams."
          detail={loadError}
        />
      ) : (
        <ModelosControls
          isOwner={isOwner}
          initialAliases={aliases}
          initialUpstreams={upstreams}
        />
      )}
    </div>
  );
}
