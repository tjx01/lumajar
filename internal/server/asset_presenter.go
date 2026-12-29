package server

import (
	"context"
	"encoding/base64"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/media"
)

var (
	emptyPeople = []struct{}{}
	emptyTags   = []tagResponseDTO{}
)

type userSummaryDTO struct {
	AvatarColor      string  `json:"avatarColor"`
	Email            string  `json:"email"`
	ID               string  `json:"id"`
	Name             *string `json:"name"`
	ProfileChangedAt string  `json:"profileChangedAt"`
	ProfileImagePath *string `json:"profileImagePath"`
}

type assetStackDTO struct {
	AssetCount     int    `json:"assetCount"`
	ID             string `json:"id"`
	PrimaryAssetID string `json:"primaryAssetId"`
}

type tagResponseDTO struct {
	Color     string `json:"color,omitempty"`
	CreatedAt string `json:"createdAt"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	ParentID  string `json:"parentId,omitempty"`
	UpdatedAt string `json:"updatedAt"`
	Value     string `json:"value"`
}

type exifResponseDTO struct {
	City             *string  `json:"city"`
	Country          *string  `json:"country"`
	DateTimeOriginal *string  `json:"dateTimeOriginal"`
	Description      *string  `json:"description"`
	ExifImageHeight  *int     `json:"exifImageHeight"`
	ExifImageWidth   *int     `json:"exifImageWidth"`
	ExposureTime     *string  `json:"exposureTime"`
	FNumber          *float64 `json:"fNumber"`
	FileSizeInByte   *int64   `json:"fileSizeInByte"`
	FocalLength      *float64 `json:"focalLength"`
	ISO              *int     `json:"iso"`
	Latitude         *float64 `json:"latitude"`
	LensModel        *string  `json:"lensModel"`
	Longitude        *float64 `json:"longitude"`
	Make             *string  `json:"make"`
	Model            *string  `json:"model"`
	ModifyDate       string   `json:"modifyDate"`
	Orientation      *string  `json:"orientation"`
	ProjectionType   *string  `json:"projectionType"`
	Rating           *int     `json:"rating"`
	State            *string  `json:"state"`
	TimeZone         *string  `json:"timeZone"`
}

type assetResponseDTO struct {
	Checksum         string           `json:"checksum"`
	CreatedAt        string           `json:"createdAt"`
	DuplicateID      *string          `json:"duplicateId"`
	Duration         *int             `json:"duration"`
	ExifInfo         *exifResponseDTO `json:"exifInfo,omitempty"`
	ExternalLibrary  string           `json:"externalLibrary,omitempty"`
	FileCreatedAt    string           `json:"fileCreatedAt"`
	FileModifiedAt   string           `json:"fileModifiedAt"`
	HasMetadata      bool             `json:"hasMetadata"`
	Height           *int             `json:"height"`
	ID               string           `json:"id"`
	IsArchived       bool             `json:"isArchived"`
	IsEdited         bool             `json:"isEdited"`
	IsFavorite       bool             `json:"isFavorite"`
	IsOffline        bool             `json:"isOffline"`
	IsTrashed        bool             `json:"isTrashed"`
	LibraryID        *string          `json:"libraryId"`
	LivePhotoVideoID *string          `json:"livePhotoVideoId"`
	LocalDateTime    string           `json:"localDateTime"`
	OriginalFileName string           `json:"originalFileName"`
	OriginalMimeType string           `json:"originalMimeType"`
	OriginalPath     string           `json:"originalPath"`
	Owner            *userSummaryDTO  `json:"owner"`
	OwnerID          string           `json:"ownerId"`
	People           []struct{}       `json:"people"`
	Stack            *assetStackDTO   `json:"stack"`
	Tags             []tagResponseDTO `json:"tags"`
	Thumbhash        *string          `json:"thumbhash"`
	Type             string           `json:"type"`
	UpdatedAt        string           `json:"updatedAt"`
	Visibility       string           `json:"visibility"`
	Width            *int             `json:"width"`
}

type presentOptions struct {
	Anonymous       bool
	OmitExif        bool
	SkipStackLookup bool
}

func buildStackSummaryDTO(sum db.StackSummary) *assetStackDTO {
	return &assetStackDTO{
		AssetCount:     sum.AssetCount,
		ID:             sum.ID,
		PrimaryAssetID: sum.PrimaryAssetID,
	}
}

func buildAssetDTOs(rows []db.SearchAssetRow, omitExif bool) []*assetResponseDTO {
	if len(rows) == 0 {
		return []*assetResponseDTO{}
	}
	// Slab-allocate DTOs and EXIF structs to cut per-asset heap allocations.
	dtos := make([]assetResponseDTO, len(rows))
	out := make([]*assetResponseDTO, len(rows))
	var exifs []exifResponseDTO
	if !omitExif {
		exifs = make([]exifResponseDTO, len(rows))
	}

	var lastOwner *userSummaryDTO
	var ownersByID map[string]*userSummaryDTO
	getOwner := func(u db.User) *userSummaryDTO {
		if lastOwner != nil && lastOwner.ID == u.ID {
			return lastOwner
		}
		if ownersByID != nil {
			if cached, ok := ownersByID[u.ID]; ok {
				lastOwner = cached
				return cached
			}
		}
		dto := &userSummaryDTO{
			AvatarColor:      u.EffectiveAvatarColor(),
			Email:            u.Email,
			ID:               u.ID,
			Name:             nullableString(u.Name),
			ProfileChangedAt: u.EffectiveProfileChangedAt(),
			ProfileImagePath: nullableString(u.ProfileImagePath),
		}
		if lastOwner != nil {
			if ownersByID == nil {
				ownersByID = make(map[string]*userSummaryDTO, 2)
				ownersByID[lastOwner.ID] = lastOwner
			}
			ownersByID[u.ID] = dto
		}
		lastOwner = dto
		return dto
	}

	for i := range rows {
		asset := &rows[i].Asset
		var livePhotoID *string
		if asset.LivePhotoVideoID != "" {
			v := asset.LivePhotoVideoID
			livePhotoID = &v
		}
		var thumbhash *string
		if asset.Thumbhash != "" {
			v := asset.Thumbhash
			thumbhash = &v
		}

		dto := &dtos[i]
		*dto = assetResponseDTO{
			Checksum:         base64.StdEncoding.EncodeToString(asset.Checksum),
			CreatedAt:        asset.CreatedAt,
			Duration:         parseDurationMS(asset.Duration),
			ExternalLibrary:  asset.ExternalLibrary,
			FileCreatedAt:    asset.FileCreatedAt,
			FileModifiedAt:   asset.FileModifiedAt,
			Height:           asset.Height,
			ID:               asset.ID,
			IsArchived:       asset.Visibility == "archive",
			IsEdited:         asset.IsEdited(),
			IsFavorite:       asset.IsFavorite,
			IsTrashed:        asset.DeletedAt != "",
			LivePhotoVideoID: livePhotoID,
			LocalDateTime:    asset.LocalDateTime,
			OriginalFileName: asset.OriginalFileName,
			OriginalMimeType: media.MimeTypeForPath(asset.OriginalFileName),
			OriginalPath:     asset.OriginalPath,
			Owner:            getOwner(rows[i].Owner),
			OwnerID:          asset.OwnerID,
			People:           emptyPeople,
			Tags:             emptyTags,
			Thumbhash:        thumbhash,
			Type:             asset.Type,
			UpdatedAt:        asset.UpdatedAt,
			Visibility:       asset.Visibility,
			Width:            asset.Width,
		}
		if !omitExif {
			exif := &rows[i].Exif
			exifs[i] = exifResponseDTO{
				City:             nullableString(exif.City),
				Country:          nullableString(exif.Country),
				DateTimeOriginal: nullableString(exif.DateTimeOriginal),
				Description:      nullableString(exif.Description),
				ExifImageHeight:  asset.Height,
				ExifImageWidth:   asset.Width,
				ExposureTime:     nullableString(exif.ExposureTime),
				FNumber:          exif.FNumber,
				FileSizeInByte:   exif.FileSizeInByte,
				FocalLength:      exif.FocalLength,
				ISO:              exif.ISO,
				Latitude:         exif.Latitude,
				LensModel:        nullableString(exif.LensModel),
				Longitude:        exif.Longitude,
				Make:             nullableString(exif.Make),
				Model:            nullableString(exif.Model),
				ModifyDate:       asset.FileModifiedAt,
				Orientation:      nullableString(exif.Orientation),
				State:            nullableString(exif.State),
				TimeZone:         nullableString(exif.TimeZone),
			}
			dto.ExifInfo = &exifs[i]
		}
		out[i] = dto
	}
	return out
}

func (s *Server) presentAsset(ctx context.Context, ownerID string, asset db.Asset, exif db.AssetExif, owner db.User, opts presentOptions) *assetResponseDTO {
	rows := []db.SearchAssetRow{{Asset: asset, Exif: exif, Owner: owner}}
	return s.presentAssets(ctx, ownerID, rows, opts)[0]
}

func (s *Server) presentAssets(ctx context.Context, ownerID string, rows []db.SearchAssetRow, opts presentOptions) []*assetResponseDTO {
	if len(rows) == 0 {
		return []*assetResponseDTO{}
	}
	items := buildAssetDTOs(rows, opts.OmitExif)
	s.enrichPresentedAssets(ctx, ownerID, rows, items, opts)
	return items
}

func (s *Server) enrichPresentedAssets(ctx context.Context, ownerID string, rows []db.SearchAssetRow, items []*assetResponseDTO, opts presentOptions) {
	if len(items) == 0 {
		return
	}
	// Hard privacy boundary: anonymous callers never run enrichment queries or expose private metadata.
	if opts.Anonymous {
		for _, it := range items {
			it.HasMetadata = false
			it.Stack = nil
			it.Tags = emptyTags
		}
		return
	}

	ids := make([]string, len(rows))
	var stackIDs []string
	for i := range rows {
		ids[i] = rows[i].Asset.ID
		if !opts.SkipStackLookup && rows[i].Asset.StackID != "" {
			stackIDs = append(stackIDs, rows[i].Asset.StackID)
		}
	}

	if metaMap, err := s.store.GetAssetsHasMetadataMap(ctx, ownerID, ids); err == nil {
		for i, id := range ids {
			if metaMap[id] {
				items[i].HasMetadata = true
			}
		}
	}
	if !opts.SkipStackLookup && len(stackIDs) > 0 {
		if sums, err := s.store.GetStackSummaries(ctx, ownerID, stackIDs); err == nil {
			for i := range rows {
				sid := rows[i].Asset.StackID
				if sid == "" {
					continue
				}
				if sum, ok := sums[sid]; ok && sum.AssetCount > 0 {
					items[i].Stack = buildStackSummaryDTO(sum)
				}
			}
		}
	}
	if tagMap, err := s.store.GetTagsForAssetsMap(ctx, ownerID, ids); err == nil {
		for i, id := range ids {
			if tags := tagMap[id]; len(tags) > 0 {
				items[i].Tags = buildTagResponses(tags)
			}
		}
	}
}
