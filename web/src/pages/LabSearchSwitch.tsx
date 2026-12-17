/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { Link } from "react-router";

import { useIsActingAdmin } from "@/hooks/useIsActingAdmin";
import { cn } from "@/lib/utils";

import { useDialogueSearchAvailable } from "./ItemDetail/components/useDialogueSearch";
import { buildQueryCatalogHref } from "./catalogSearchParams";

// The lab's "Search for: Titles | Understory" switch. It shows to administrators
// on a server with dialogue search on, above the search page's field. The
// Understory tab carries the typed text across. The Understory view itself has
// no switch: it opens on its own heading.

export function LabSearchSwitch({ query, className }: { query: string; className?: string }) {
  const admin = useIsActingAdmin();
  const available = useDialogueSearchAvailable();
  if (!admin || !available) return null;
  const text = query.trim();
  const dialogueQuery = new URLSearchParams({ ...(text ? { q: text } : {}), mode: "line" });
  const tabs = [
    { id: "titles", label: "Titles", href: buildQueryCatalogHref(text || undefined) },
    { id: "understory", label: "Understory", href: `/dialogue?${dialogueQuery.toString()}` },
  ] as const;
  return (
    <nav aria-label="Search for" className={cn("border-border flex gap-7 border-b", className)}>
      {tabs.map((tab) => (
        <Link
          key={tab.id}
          to={tab.href}
          aria-current={tab.id === "titles" ? "page" : undefined}
          className="text-muted-foreground focus-visible:ring-ring aria-[current=page]:border-foreground aria-[current=page]:text-foreground -mb-px border-b-2 border-transparent pb-3 text-base font-semibold outline-none focus-visible:ring-2"
        >
          {tab.label}
        </Link>
      ))}
    </nav>
  );
}
