import { Boxes, FolderGit2, KeyRound, Network, Package, Server, UserRound, type LucideIcon } from "lucide-react";

// The navigation of the window, as data: the sidebar renders this list and
// nothing else decides what appears there. A screen is added here and in
// routes.tsx in the same change.

export interface NavigationItem {
  to: "/" | "/projects" | "/profiles" | "/setups" | "/access" | "/remotes" | "/host";
  label: string;
  icon: LucideIcon;
}

export const navigation: { title: string; items: NavigationItem[] }[] = [
  { title: "Fleet", items: [{ to: "/", label: "Sandboxes", icon: Boxes }] },
  {
    title: "Configuration",
    items: [
      { to: "/projects", label: "Projects", icon: FolderGit2 },
      { to: "/profiles", label: "Auth profiles", icon: UserRound },
      { to: "/setups", label: "Agent setup", icon: Package },
      { to: "/access", label: "Access", icon: KeyRound },
    ],
  },
  {
    title: "System",
    items: [
      { to: "/remotes", label: "Remotes", icon: Network },
      { to: "/host", label: "Host", icon: Server },
    ],
  },
];
