// Display names plugins bring along (manifest "labels"): plugin -> locale -> key -> text.
import { currentLocale, SOURCE_LOCALE } from './i18n/index.js';

// loaded before the first screen renders, like the language
export const pluginLabels = { all: {} };

// pluginText: a plugin's text for key in the current language, else English, else fallback.
export function pluginText(plugin, key, fallback = key) {
  const l = pluginLabels.all[plugin];
  return l?.[currentLocale()]?.[key] ?? l?.[SOURCE_LOCALE]?.[key] ?? fallback;
}

// labelAnywhere: for a name whose plugin isn't known at this point.
export function labelAnywhere(key, fallback = key) {
  for (const plugin of Object.keys(pluginLabels.all)) {
    const t = pluginText(plugin, key, '');
    if (t) return t;
  }
  return fallback;
}
