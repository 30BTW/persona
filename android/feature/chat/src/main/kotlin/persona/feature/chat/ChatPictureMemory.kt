package persona.feature.chat

/** The chats' pictures that the process keeps for scrolling back; a row on screen holds its own. */
object ChatPictureMemory {
    /** Lets go of the pictures in replies: the last ones are also on disk. */
    fun trimReplyPictures() = LocalMarkdownImages.clearCaches()

    /** Lets go of the photos sent with messages: a computer sends them again. */
    fun trimPhotos() = AttachedPhotos.clearCaches()
}
