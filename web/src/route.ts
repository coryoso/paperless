const views = [
  "overview",
  "processing",
  "review",
  "documents",
  "settings",
] as const;

export type View = (typeof views)[number];
// id is the open document, or empty for views without one.
export type Route = { view: View; id: string };

export function parseRoute(path: string): Route {
  const [name, rawID = ""] = path.split("/").filter(Boolean);
  const view = views.find((item) => item === name) ?? "overview";
  if (view === "overview" || view === "settings") return { view, id: "" };
  try {
    return { view, id: decodeURIComponent(rawID) };
  } catch {
    return { view, id: "" }; // Malformed escape sequence
  }
}

export function routePath({ view, id }: Route): string {
  if (view === "overview") return "/";
  return id ? `/${view}/${encodeURIComponent(id)}` : `/${view}`;
}
