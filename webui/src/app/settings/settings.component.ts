import { Component, inject, OnInit } from "@angular/core";
import { Apollo } from "apollo-angular";
import { catchError, EMPTY } from "rxjs";
import * as generated from "../graphql/generated";
import { AppModule } from "../app.module";
import { contentTypeList } from "../torrents/content-types";
import { ErrorsService } from "../errors/errors.service";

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
  checked: Record<string, boolean> = {};
  collectAll = true;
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
        const collected = result.data?.settings.collectContentTypes ?? [];
        this.collectAll = collected.length === 0;
        const selected = new Set(collected);
        for (const contentType of this.allContentTypes) {
          this.checked[contentType.key] =
            !this.collectAll && selected.has(this.serverValue(contentType.key));
        }
        this.loading = false;
      });
  }

  serverValue(key: string): string {
    return key === "null" ? "unknown" : key;
  }

  onCollectAllChange(checked: boolean): void {
    this.collectAll = checked;
    if (checked) {
      for (const contentType of this.allContentTypes) {
        this.checked[contentType.key] = false;
      }
    }
    this.saved = false;
  }

  onCategoryChange(key: string, checked: boolean): void {
    this.checked[key] = checked;
    if (checked) {
      this.collectAll = false;
    }
    this.saved = false;
  }

  get selectionCount(): number {
    return Object.values(this.checked).filter((v) => v).length;
  }

  save(): void {
    if (this.saving) {
      return;
    }
    this.saving = true;
    const contentTypes = this.collectAll
      ? []
      : this.allContentTypes
          .filter((contentType) => this.checked[contentType.key])
          .map((contentType) => this.serverValue(contentType.key));
    this.apollo
      .mutate<
        generated.SettingsSetCollectContentTypesMutation,
        generated.SettingsSetCollectContentTypesMutationVariables
      >({
        mutation: generated.SettingsSetCollectContentTypesDocument,
        variables: { contentTypes },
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
