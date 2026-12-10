import { isRecord } from "@stream-io/stream-agents/react";

/** The Chart.js chart types a reply can draw. */
export const CHART_TYPES = ["pie", "bar", "line", "bubble", "doughnut", "polarArea", "radar", "scatter"] as const;

export type ChartType = (typeof CHART_TYPES)[number];

const chartTypes = new Set<string>(CHART_TYPES);

/** A Chart.js config a reply wrote, as far as this package draws one. */
export type ChartConfig = {
  readonly type: ChartType;
  readonly data: { readonly datasets: readonly Record<string, unknown>[]; readonly [key: string]: unknown };
};

const isColors = (value: unknown) =>
  value === undefined || typeof value === "string" || (Array.isArray(value) && value.every((item) => typeof item === "string"));

const isNumberOrUndefined = (value: unknown) => value === undefined || typeof value === "number";

const isPoint = (value: unknown) =>
  typeof value === "number" ||
  (isRecord(value) && typeof value["x"] === "number" && typeof value["y"] === "number" && isNumberOrUndefined(value["r"]));

const isLabels = (value: unknown) =>
  value === undefined || (Array.isArray(value) && value.every((item) => typeof item === "string" || typeof item === "number"));

const isDataset = (value: unknown) =>
  isRecord(value) &&
  Array.isArray(value["data"]) &&
  value["data"].every(isPoint) &&
  ["backgroundColor", "borderColor", "hoverBackgroundColor", "hoverBorderColor", "pointBackgroundColor"].every((key) =>
    isColors(value[key]),
  ) &&
  ["borderWidth", "pointRadius", "tension"].every((key) => isNumberOrUndefined(value[key])) &&
  (value["label"] === undefined || typeof value["label"] === "string") &&
  (value["fill"] === undefined || typeof value["fill"] === "boolean");

/**
 * The chart a code block's JSON describes, or undefined when it is not a Chart.js config this
 * package draws: a known type, and datasets of numbers or points with colors as strings. Nothing
 * else the model wrote, such as callbacks or plugins, reaches Chart.js.
 */
export const parseChartConfig = (json: string): ChartConfig | undefined => {
  let parsed: unknown;
  try {
    parsed = JSON.parse(json);
  } catch {
    return undefined;
  }
  if (!isRecord(parsed) || typeof parsed["type"] !== "string" || !chartTypes.has(parsed["type"])) {
    return undefined;
  }
  const data = parsed["data"];
  if (!isRecord(data) || !Array.isArray(data["datasets"]) || !data["datasets"].every(isDataset)) {
    return undefined;
  }
  if (!isLabels(data["labels"]) || !isLabels(data["xLabels"]) || !isLabels(data["yLabels"])) {
    return undefined;
  }
  const { datasets, labels, xLabels, yLabels } = data;
  return {
    type: parsed["type"] as ChartType,
    data: {
      datasets: datasets as Record<string, unknown>[],
      ...(labels === undefined ? {} : { labels }),
      ...(xLabels === undefined ? {} : { xLabels }),
      ...(yLabels === undefined ? {} : { yLabels }),
    },
  };
};
