package persona.core.contracts.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/** Native groups and projects in host order, including empty groups and ungrouped projects. */
@Serializable
data class ProjectGroupCatalog(
    val revision: String,
    val groups: List<Group>,
    val projects: List<Project>,
    @SerialName("changed_group_id") val changedGroupId: String? = null,
) {
    @Serializable
    data class Group(
        val id: String, val name: String, val path: String,
        @SerialName("can_delete") val canDelete: Boolean,
        @SerialName("project_count") val projectCount: Int,
        @SerialName("parent_id") val parentId: String? = null,
    )

    @Serializable
    data class Project(
        val id: String, val name: String, val path: String,
        @SerialName("group_id") val groupId: String? = null,
    )
}

/** An edit applies to exactly the snapshot the person reviewed. Removing membership is always explicit. */
sealed interface ProjectGroupChange {
    val revision: String

    data class Create(override val revision: String, val name: String, val parentId: String?) : ProjectGroupChange
    data class Rename(override val revision: String, val groupId: String, val name: String) : ProjectGroupChange
    data class ConfirmDelete(override val revision: String, val groupId: String) : ProjectGroupChange
    data class Move(override val revision: String, val projectId: String, val groupId: String) : ProjectGroupChange
    data class Ungroup(override val revision: String, val projectId: String) : ProjectGroupChange
}
