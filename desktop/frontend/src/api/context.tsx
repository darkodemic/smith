import { createContext, useContext, type ReactNode } from "react";
import type { SmithAPI } from "./index";

const ApiContext = createContext<SmithAPI | null>(null);

/** ApiProvider gives the screens their SmithAPI: the real one in the application, the fake one in tests. */
export function ApiProvider({ api, children }: { api: SmithAPI; children: ReactNode }) {
  return <ApiContext.Provider value={api}>{children}</ApiContext.Provider>;
}

export function useApi(): SmithAPI {
  const api = useContext(ApiContext);
  if (!api) throw new Error("useApi outside of an ApiProvider");
  return api;
}
