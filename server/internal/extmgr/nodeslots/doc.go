// Package nodeslots decides, for one computer, which extensions' files stay there, which go, and which installation
// may use them.
//
// A slot (an extension's directory on a computer) stays while the extension is installed or its data is kept for a
// reinstall. That is read from the database at every sync, so a computer that was away needs no message about what it
// missed. One recorded fact says whose files an installation may use: the installation its data continues from
// (db.ExtensionNodeData.Since). The node says which installation its files belong to (proto.PluginNodeIdentity),
// because every installation is bound there before its program first runs. Files bound to an earlier installation than
// Since were removed by the owner and go. Files that cannot be told apart stay, and the program does not run on them.
//
//persona:layer library
package nodeslots
