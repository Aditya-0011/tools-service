package faults

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	ErrInternal         = status.Error(codes.Internal, "Internal server error")
	ErrInternalCreate   = status.Error(codes.Internal, "Error creating resource")
	ErrInternalUpdate   = status.Error(codes.Internal, "Error updating resource")
	ErrInternalDelete   = status.Error(codes.Internal, "Error deleting resource")
	ErrNoteNotFound     = status.Error(codes.NotFound, "Note not found")
	ErrFolderNotFound   = status.Error(codes.NotFound, "Folder not found")
	ErrNoteExists       = status.Error(codes.AlreadyExists, "A note with this title already exists in this folder")
	ErrFolderClash      = status.Error(codes.AlreadyExists, "A note with the same title already exists in the destination folder")
	ErrInvalidPath      = status.Error(codes.InvalidArgument, "Folder or title is not valid")
	ErrInvalidLock      = status.Error(codes.InvalidArgument, "Editor id or label is not valid")
	ErrInvalidQuota     = status.Error(codes.InvalidArgument, "Quota limits are not valid")
	ErrFolderIntoItself = status.Error(codes.InvalidArgument, "A folder cannot be moved into itself or one of its subfolders")
	ErrFolderLimits     = status.Error(codes.InvalidArgument, "Moving this folder would exceed the folder depth or length limit")
	ErrLockLost         = status.Error(codes.Aborted, "You no longer hold the edit lock for this note.")
	ErrVersionConflict  = status.Error(codes.Aborted, "This note was changed elsewhere.")
	ErrNoteLocked       = status.Error(codes.Aborted, "This note is being edited on another device.")
	ErrFolderLocked     = status.Error(codes.Aborted, "A note in this folder is being edited on another device.")
	ErrNoteLimit        = status.Error(codes.FailedPrecondition, "You have reached your note limit. Delete some notes or ask an admin to raise it.")
	ErrStorageLimit     = status.Error(codes.FailedPrecondition, "This would exceed your notes storage limit. Free up space or ask an admin to raise it.")
	ErrPatternNotFound  = status.Error(codes.NotFound, "Pattern not found")
	ErrPatternExists    = status.Error(codes.AlreadyExists, "A pattern with this title already exists.")
	ErrInvalidPattern   = status.Error(codes.InvalidArgument, "Title, pattern or delimiter is not valid")
	ErrPatternLimit     = status.Error(codes.FailedPrecondition, "You can save up to 200 patterns.")
)
