// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package validator

import (
	"github.com/incurl/riff/pb/miniflux/locale"
	"github.com/incurl/riff/pb/miniflux/model"
)

// ValidateCategoryCreation validates category creation.
func ValidateCategoryCreation(store Store, userID string, request *model.CategoryCreationRequest) *locale.LocalizedError {
	if request.Title == "" {
		return locale.NewLocalizedError("error.title_required")
	}

	if store.CategoryTitleExists(userID, request.Title) {
		return locale.NewLocalizedError("error.category_already_exists")
	}

	return nil
}

// ValidateCategoryModification validates category modification.
func ValidateCategoryModification(store Store, userID, categoryID string, request *model.CategoryModificationRequest) *locale.LocalizedError {
	if request.Title != nil {
		if *request.Title == "" {
			return locale.NewLocalizedError("error.title_required")
		}

		if store.AnotherCategoryExists(userID, categoryID, *request.Title) {
			return locale.NewLocalizedError("error.category_already_exists")
		}
	}

	return nil
}
