"use client";

/**
 * LoadError — what a page shows when its server-side read failed: the message
 * once, the cause when it adds something, and a way to try again.
 *
 * "Tentar de novo" calls `router.refresh()`, which re-runs the page's server
 * read without a full reload. It runs inside a transition so the button shows
 * that the attempt is in progress until the new render arrives.
 *
 * @module load-error
 */

import { RotateCw } from "lucide-react";
import { useRouter } from "next/navigation";
import { useTransition } from "react";

import { Button } from "@/components/ui/button";

/**
 * @param title  What could not be loaded, as a full sentence.
 * @param detail The underlying error message. Left out when it is empty or
 *               only repeats (part of) the title.
 */
export function LoadError({ title, detail }: { title: string; detail?: string | null }) {
  const router = useRouter();
  const [pending, startTransition] = useTransition();

  const cause = detail?.trim() ?? "";
  const showCause = cause !== "" && !title.trim().includes(cause);

  return (
    <div className="flex flex-col items-start gap-3">
      {/* Only the message is the alert: a live region reads all of its
          content aloud, and the button is not part of the news. */}
      <div role="alert" className="flex flex-col gap-1">
        <p className="text-[14px] text-destructive">{title}</p>
        {showCause && <p className="text-[12px] break-words text-muted-foreground">{cause}</p>}
      </div>
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={pending}
        onClick={() => startTransition(() => router.refresh())}
      >
        <RotateCw aria-hidden />
        {pending ? "Tentando…" : "Tentar de novo"}
      </Button>
    </div>
  );
}
