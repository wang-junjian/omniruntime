import Link from "next/link";
import type { ReactNode } from "react";

interface AppShellProps {
  section: "models" | "tasks" | "playground";
  title: string;
  description: string;
  children: ReactNode;
}

export function AppShell({ section, title, description, children }: AppShellProps) {
  return (
    <div className="min-h-screen lg:grid lg:grid-cols-[13rem_minmax(0,1fr)]">
      <aside className="border-b border-line bg-panel lg:border-r lg:border-b-0">
        <div className="px-5 py-5 lg:px-6 lg:py-7">
          <Link href="/" className="text-lg font-semibold tracking-tight text-ink">
            OmniRuntime
          </Link>
          <p className="mt-1 text-xs text-muted">本机模型运行时</p>
        </div>
        <nav aria-label="主导航" className="flex gap-2 px-3 pb-4 lg:block lg:space-y-1 lg:pt-2">
          <NavLink href="/" active={section === "models"}>我的模型</NavLink>
          <NavLink href="/tasks" active={section === "tasks"}>任务</NavLink>
          <NavLink href="/playground" active={section === "playground"}>Playground</NavLink>
        </nav>
      </aside>

      <main className="min-w-0">
        <header className="border-b border-line px-5 py-7 sm:px-8 lg:px-10 lg:py-9">
          <h1 className="text-2xl font-semibold tracking-tight text-ink sm:text-3xl">{title}</h1>
          <p className="mt-2 max-w-2xl text-sm leading-6 text-muted">{description}</p>
        </header>
        {children}
      </main>
    </div>
  );
}

function NavLink({ href, active, children }: { href: string; active: boolean; children: ReactNode }) {
  return (
    <Link
      href={href}
      aria-current={active ? "page" : undefined}
      className={`block border-l-2 px-3 py-2 text-sm font-medium ${
        active ? "border-steel bg-steel-soft text-steel" : "border-transparent text-muted hover:text-ink"
      }`}
    >
      {children}
    </Link>
  );
}
