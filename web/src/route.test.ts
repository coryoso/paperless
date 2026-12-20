import { expect, test } from "bun:test";
import { parseRoute, routePath, type Route } from "./route";

test("every view keeps its document across a reload", () => {
  const routes: [Route, string][] = [
    [{ view: "overview", id: "" }, "/"],
    [{ view: "processing", id: "" }, "/processing"],
    [{ view: "processing", id: "job-1" }, "/processing/job-1"],
    [{ view: "review", id: "a/b c" }, "/review/a%2Fb%20c"],
    [{ view: "documents", id: "job-1" }, "/documents/job-1"],
    [{ view: "settings", id: "" }, "/settings"],
  ];
  for (const [route, path] of routes) {
    expect(routePath(route)).toBe(path);
    expect(parseRoute(path)).toEqual(route);
  }
});

test("unknown and malformed addresses open a usable view", () => {
  expect(parseRoute("/nope/job-1")).toEqual({ view: "overview", id: "" });
  expect(parseRoute("/review/")).toEqual({ view: "review", id: "" });
  expect(parseRoute("/review/%E0%A4%A")).toEqual({ view: "review", id: "" });
});
