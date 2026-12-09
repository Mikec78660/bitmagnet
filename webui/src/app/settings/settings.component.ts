import { Component, inject, OnInit } from "@angular/core";
import { Apollo } from "apollo-angular";
import { catchError, EMPTY } from "rxjs";
import * as generated from "../graphql/generated";
import { AppModule } from "../app.module";
import { contentTypeList } from "../torrents/content-types";
import { ErrorsService } from "../errors/errors.service";
import translations from "../i18n/translations";

export interface UiCollectRule {
  contentTypes: string[];
  resolutions: string[];
  languages: string[];
}

export interface FacetOption {
  ruleIndex: number;
  facet: "resolutions" | "languages";
  value: string;
  label: string;
  selected: boolean;
}

export const resolutionOptions = [
  "360p",
  "480p",
  "540p",
  "576p",
  "720p",
  "1080p",
  "1440p",
  "2160p",
  "4320p",
];

@Component({
  selector: "app-settings",
  standalone: true,
  imports: [AppModule],
  templateUrl: "./settings.component.html",
  styleUrl: "./settings.component.scss",
})
export class SettingsComponent implements OnInit {
  apollo = inject(Apollo);
  private errorsService = inject(ErrorsService);

  allContentTypes = contentTypeList;
  resolutions = resolutionOptions;
  languages: { code: string; name: string }[] = Object.entries(
    ((translations as any).en?.languages ?? {}) as Record<string, string>,
  )
    .map(([code, name]) => ({ code, name }))
    .sort((a, b) => a.name.localeCompare(b.name));

  collectAll = true;
  rules: UiCollectRule[] = [];
  languageFilters: Record<number, string> = {};
  loading = true;
  saving = false;
  saved = false;

  ngOnInit(): void {
    this.apollo
      .query<generated.SettingsCollectContentTypesQuery>({
        query: generated.SettingsCollectContentTypesDocument,
      })
      .pipe(
        catchError((error: Error) => {
          this.errorsService.addError(error.message);
          this.loading = false;
          return EMPTY;
        }),
      )
      .subscribe((result) => {
        const rules = result.data?.settings.collectRules ?? [];
        this.collectAll = rules.length === 0;
        this.rules = rules.map((rule) => ({
          contentTypes: (rule.contentTypes ?? []).map((value) =>
            value === "unknown" ? "null" : value,
          ),
          resolutions: [...(rule.resolutions ?? [])],
          languages: [...(rule.languages ?? [])],
        }));
        this.loading = false;
      });
  }

  serverValue(key: string): string {
    return key === "null" ? "unknown" : key;
  }

  onCollectAllChange(checked: boolean): void {
    this.collectAll = checked;
    this.saved = false;
  }

  addRule(): void {
    this.rules = [
      ...this.rules,
      { contentTypes: [], resolutions: [], languages: [] },
    ];
    this.collectAll = false;
    this.saved = false;
  }

  removeRule(index: number): void {
    this.rules.splice(index, 1);
    delete this.languageFilters[index];
    this.saved = false;
  }

  isIn(list: string[], value: string): boolean {
    return list.includes(value);
  }

  toggleIn(list: string[], value: string, checked: boolean): string[] {
    const has = list.indexOf(value) >= 0;
    if (checked && !has) {
      this.saved = false;
      return [...list, value];
    }
    if (!checked && has) {
      this.saved = false;
      return list.filter((item) => item !== value);
    }
    return list;
  }

  toggleFacet(
    ruleIndex: number,
    facet: "resolutions" | "languages",
    value: string,
    checked: boolean,
  ): void {
    const rule = this.rules[ruleIndex];
    if (!rule) {
      return;
    }
    rule[facet] = this.toggleIn(rule[facet], value, checked);
  }

  toggleContentType(ruleIndex: number, value: string, checked: boolean): void {
    const rule = this.rules[ruleIndex];
    if (!rule) {
      return;
    }
    rule.contentTypes = this.toggleIn(rule.contentTypes, value, checked);
  }

  onChipSelectionChange(checked: boolean, option: FacetOption): void {
    this.toggleFacet(option.ruleIndex, option.facet, option.value, checked);
  }

  resolutionOptionsFor(ruleIndex: number): FacetOption[] {
    const rule = this.rules[ruleIndex];
    return this.resolutions.map((value) => ({
      ruleIndex,
      facet: "resolutions" as const,
      value,
      label: value,
      selected: !!rule && rule.resolutions.includes(value),
    }));
  }

  filteredLanguageOptionsFor(ruleIndex: number): FacetOption[] {
    const rule = this.rules[ruleIndex];
    return this.filteredLanguages(ruleIndex).map((language) => ({
      ruleIndex,
      facet: "languages" as const,
      value: language.code,
      label: language.name,
      selected: !!rule && rule.languages.includes(language.code),
    }));
  }

  ruleHasFilters(rule: UiCollectRule): boolean {
    return (
      rule.contentTypes.length + rule.resolutions.length + rule.languages.length >
      0
    );
  }

  filteredLanguages(index: number): { code: string; name: string }[] {
    const filter = (this.languageFilters[index] ?? "").toLowerCase();
    if (!filter) {
      return this.languages;
    }
    return this.languages.filter(
      (language) =>
        language.name.toLowerCase().includes(filter) ||
        language.code.includes(filter),
    );
  }

  get canSave(): boolean {
    return !this.saving && (this.collectAll || this.rules.length > 0);
  }

  optimizing = false;
  optimizeResult: string | null = null;

  optimizeDatabase(): void {
    if (this.optimizing) {
      return;
    }
    this.optimizing = true;
    this.optimizeResult = null;
    this.apollo
      .mutate<generated.SettingsOptimizeDatabaseMutation>({
        mutation: generated.SettingsOptimizeDatabaseDocument,
      })
      .pipe(
        catchError((error: Error) => {
          this.errorsService.addError(error.message);
          this.optimizing = false;
          return EMPTY;
        }),
      )
      .subscribe((result) => {
        this.optimizing = false;
        const data = result.data?.settings?.optimizeDatabase;
        if (data) {
          this.optimizeResult = `${data.sizeBefore} → ${data.sizeAfter} (${data.durationSeconds.toFixed(1)}s)`;
        }
      });
  }

  save(): void {
    if (this.saving) {
      return;
    }
    this.saving = true;
    const rules: generated.CollectRuleInput[] = this.collectAll
      ? []
      : this.rules.map((rule) => ({
          contentTypes: rule.contentTypes.map((value) => this.serverValue(value)),
          resolutions: [...rule.resolutions],
          languages: [...rule.languages],
        }));
    this.apollo
      .mutate<
        generated.SettingsSetCollectRulesMutation,
        generated.SettingsSetCollectRulesMutationVariables
      >({
        mutation: generated.SettingsSetCollectRulesDocument,
        variables: { rules },
      })
      .pipe(
        catchError((error: Error) => {
          this.errorsService.addError(error.message);
          this.saving = false;
          return EMPTY;
        }),
      )
      .subscribe(() => {
        this.saving = false;
        this.saved = true;
      });
  }
}
