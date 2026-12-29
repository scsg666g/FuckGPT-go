import { useEffect, useMemo, useState } from "react";
import {
  Cloud,
  Film,
  Gauge,
  ImageOff,
  Megaphone,
  Save,
  ShieldAlert,
  Type,
  Zap,
} from "lucide-react";
import { apiFetch, cn } from "@/lib/utils";
import { getConfig, invalidateConfigCache } from "@/lib/app-data";
import { useI18n } from "@/lib/i18n-context";
import type { TranslationKey } from "@/lib/i18n";
import { Button } from "@/components/ui/button";
import "./settings.css";
import "./browser-resources.css";

type ResourceOption = {
  key: string;
  titleKey: TranslationKey;
  descKey: TranslationKey;
  icon: typeof ImageOff;
};

const RESOURCE_OPTIONS: ResourceOption[] = [
  {
    key: "browser_block_images",
    titleKey: "browserResources.images.title",
    descKey: "browserResources.images.desc",
    icon: ImageOff,
  },
  {
    key: "browser_block_fonts",
    titleKey: "browserResources.fonts.title",
    descKey: "browserResources.fonts.desc",
    icon: Type,
  },
  {
    key: "browser_block_media",
    titleKey: "browserResources.media.title",
    descKey: "browserResources.media.desc",
    icon: Film,
  },
  {
    key: "browser_block_telemetry",
    titleKey: "browserResources.telemetry.title",
    descKey: "browserResources.telemetry.desc",
    icon: Cloud,
  },
  {
    key: "browser_block_ads",
    titleKey: "browserResources.ads.title",
    descKey: "browserResources.ads.desc",
    icon: Megaphone,
  },
];

const FALLBACK_VALUES: Record<string, string> = {
  browser_block_images: "false",
  browser_block_fonts: "false",
  browser_block_media: "false",
  browser_block_telemetry: "true",
  browser_block_ads: "true",
};

export default function BrowserResources() {
  const { t } = useI18n();
  const [form, setForm] = useState<Record<string, string>>(FALLBACK_VALUES);
  const [loaded, setLoaded] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saved, setSaved] = useState(false);
  const [loadError, setLoadError] = useState(false);
  const [saveError, setSaveError] = useState(false);

  useEffect(() => {
    getConfig()
      .then((cfg) => {
        const next: Record<string, string> = { ...FALLBACK_VALUES };
        for (const option of RESOURCE_OPTIONS) {
          const value = cfg[option.key];
          if (typeof value === "string") next[option.key] = value;
          else if (typeof value === "boolean") next[option.key] = String(value);
        }
        setForm(next);
        setLoadError(false);
        setLoaded(true);
      })
      .catch(() => setLoadError(true));
  }, []);

  const enabledCount = useMemo(
    () => RESOURCE_OPTIONS.filter((option) => form[option.key] === "true").length,
    [form],
  );

  const applyPreset = (mode: "traffic" | "human") => {
    setForm((previous) => {
      const next = { ...previous };
      for (const option of RESOURCE_OPTIONS) {
        if (mode === "traffic") {
          next[option.key] = "true";
        } else {
          next[option.key] = option.key === "browser_block_ads" ? "true" : "false";
        }
      }
      return next;
    });
    setSaved(false);
  };

  const save = async () => {
    setSaving(true);
    setSaveError(false);
    setSaved(false);
    try {
      const data: Record<string, string> = {};
      for (const option of RESOURCE_OPTIONS) {
        data[option.key] = form[option.key] === "true" ? "true" : "false";
      }
      await apiFetch("/config", {
        method: "PUT",
        body: JSON.stringify({ data }),
      });
      invalidateConfigCache();
      setSaved(true);
      setTimeout(() => setSaved(false), 2500);
    } catch {
      setSaveError(true);
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="resource-page">
      <aside className="resource-sidebar" aria-label={t("browserResources.sidebarTitle")}>
        <div className="resource-sidebar-head">
          <span className="resource-sidebar-orb"><Gauge size={19} /></span>
          <div>
            <strong>{t("browserResources.sidebarTitle")}</strong>
            <span>{t("browserResources.sidebarSubtitle")}</span>
          </div>
        </div>
        <p className="resource-sidebar-desc">{t("browserResources.sidebarDesc")}</p>

        <div className="resource-summary" aria-live="polite">
          <span>{t("browserResources.summary", { count: enabledCount, total: RESOURCE_OPTIONS.length })}</span>
          <div className="resource-summary-bar" aria-hidden="true">
            <span style={{ width: `${(enabledCount / RESOURCE_OPTIONS.length) * 100}%` }} />
          </div>
        </div>

        <div className="resource-toggle-list">
          {RESOURCE_OPTIONS.map((option) => {
            const Icon = option.icon;
            const checked = form[option.key] === "true";
            return (
              <label key={option.key} className={cn("resource-toggle-row", checked && "is-active")}>
                <span className="resource-toggle-copy">
                  <span className="resource-toggle-title">
                    <Icon size={15} />
                    {t(option.titleKey)}
                  </span>
                  <span className="resource-toggle-desc">{t(option.descKey)}</span>
                </span>
                <input
                  type="checkbox"
                  className="setting-switch"
                  checked={checked}
                  disabled={!loaded || saving}
                  aria-label={t(option.titleKey)}
                  onChange={(event) => {
                    setForm((previous) => ({
                      ...previous,
                      [option.key]: String(event.target.checked),
                    }));
                    setSaved(false);
                  }}
                />
              </label>
            );
          })}
        </div>

        <div className="resource-presets">
          <button
            type="button"
            className="resource-preset-btn"
            onClick={() => applyPreset("traffic")}
            disabled={!loaded || saving}
          >
            <Zap size={14} />{t("browserResources.preset.traffic")}
          </button>
          <button
            type="button"
            className="resource-preset-btn"
            onClick={() => applyPreset("human")}
            disabled={!loaded || saving}
          >
            <ShieldAlert size={14} />{t("browserResources.preset.human")}
          </button>
        </div>

        <Button onClick={save} disabled={!loaded || saving} className="w-full">
          <Save className="mr-2 h-4 w-4" />
          {saved
            ? `${t("common.saved")} ✓`
            : saving
              ? t("common.saving")
              : t("browserResources.save")}
        </Button>

        {saved && <p role="status" className="resource-feedback is-success">{t("browserResources.saved")}</p>}
        {loadError && <p role="alert" className="resource-feedback is-error">{t("browserResources.loadError")}</p>}
        {saveError && <p role="alert" className="resource-feedback is-error">{t("browserResources.saveError")}</p>}
      </aside>

      <section className="resource-panel">
        <header className="resource-hero">
          <span className="resource-hero-kicker">TRAFFIC CONTROL</span>
          <h1>{t("browserResources.title")}</h1>
          <p>{t("browserResources.subtitle")}</p>
        </header>

        <div className="resource-guidance-grid">
          <article className="resource-guidance-card">
            <span className="resource-guidance-icon"><Gauge size={18} /></span>
            <div>
              <h2>{t("browserResources.effectiveTitle")}</h2>
              <p>{t("browserResources.effectiveDesc")}</p>
              <ol className="resource-steps">
                <li>{t("browserResources.effectiveStep1")}</li>
                <li>{t("browserResources.effectiveStep2")}</li>
                <li>{t("browserResources.effectiveStep3")}</li>
              </ol>
            </div>
          </article>

          <article className="resource-guidance-card resource-guidance-warn">
            <span className="resource-guidance-icon"><ShieldAlert size={18} /></span>
            <div>
              <h2>{t("browserResources.riskTitle")}</h2>
              <p>{t("browserResources.riskDesc")}</p>
            </div>
          </article>

          <article className="resource-guidance-card">
            <span className="resource-guidance-icon"><Zap size={18} /></span>
            <div>
              <h2>{t("browserResources.trafficTitle")}</h2>
              <p>{t("browserResources.trafficHint")}</p>
            </div>
          </article>
        </div>
      </section>
    </div>
  );
}
